// Command tiku-bridge 提供无 UI、零外部数据库驱动的跨语言 Sidecar 与子进程桥接服务。
//
// 支持两种零额外依赖传输形态：
//   - serve：HTTP/JSON（支持 TCP 与 unix:// 本地套接字，含语义化 REST、multipart/form-data 与 /v1/rpc）
//   - stdio：行分隔 JSON-Envelope（NDJSON）子进程通道，支持并发多路复用与 bridge.cancel 实时取消
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/netguard"
)

const defaultMaxBodyBytes int64 = 64 << 20

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("用法: tiku-bridge <serve|stdio> [选项]")
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "stdio":
		return runStdioCmd(args[1:], stdin, stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, "用法: tiku-bridge <serve|stdio> [选项]")
		fmt.Fprintln(stdout, "  serve  启动 HTTP/JSON 或 Unix Socket 协议服务")
		fmt.Fprintln(stdout, "  stdio  启动 stdin/stdout NDJSON 并发子进程通道")
		return nil
	default:
		return fmt.Errorf("未知子命令 %q，支持 serve 或 stdio", args[0])
	}
}

func runServe(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "127.0.0.1:18093", "监听地址，支持 host:port 或 unix:///path/to/socket")
	tokenEnv := fs.String("token-env", "", "保存 Bearer 鉴权令牌的环境变量名")
	allowInsecureNoAuth := fs.Bool("allow-insecure-no-auth", false, "允许在非回环 TCP 地址无鉴权监听（仅限受控内网）")
	networkPolicy := fs.String("network-policy", string(contract.NetworkPolicyServerStrict), "上游网络策略：server_strict / server_local_test / client_system")
	allowLoopback := fs.Bool("allow-loopback", false, "允许访问回环地址上游（仅用于本地测试）")
	allowFakeIP := fs.Bool("allow-fake-ip", false, "允许访问 198.18.0.0/15 TUN Fake-IP（需配合本地测试模式）")
	caFile := fs.String("ca-file", "", "可选上游自定义根证书 PEM 文件路径")
	timeoutMS := fs.Int64("timeout-ms", contract.DefaultTimeoutMS, "单次上游调用超时（毫秒）")
	maxBodyBytes := fs.Int64("max-body-bytes", defaultMaxBodyBytes, "单次 HTTP 请求体上限（字节）")
	enableEngine := fs.Bool("enable-engine", false, "启用可选有状态内存 Engine 路由（/v1/engine/*）")
	cacheKeyMode := fs.String("cache-key-mode", string(contract.CacheKeyModeV2), "缓存键规范版本：v2 或 v1")
	if err := fs.Parse(args); err != nil {
		return err
	}

	token := ""
	if envName := strings.TrimSpace(*tokenEnv); envName != "" {
		token = strings.TrimSpace(os.Getenv(envName))
		if token == "" {
			return fmt.Errorf("环境变量 %s 未设置或为空", envName)
		}
	}

	isUnix := strings.HasPrefix(*listen, "unix://")
	if !isUnix && token == "" && !*allowInsecureNoAuth {
		host, _, err := net.SplitHostPort(*listen)
		if err != nil {
			return fmt.Errorf("监听地址无效: %w", err)
		}
		if host == "" || !netguard.IsLoopbackHost(host) {
			return errors.New("非回环 TCP 监听必须通过 --token-env 配置鉴权令牌，或显式开启 --allow-insecure-no-auth")
		}
	}

	policy := contract.NetworkPolicy(strings.TrimSpace(*networkPolicy))
	if err := validateCLINetworkPolicy(policy); err != nil {
		return err
	}

	cfg := contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy:       policy,
			AllowLoopback:       *allowLoopback,
			AllowFakeIP:         *allowFakeIP,
			AllowLocalFileMedia: false, // HTTP 服务端强制禁止读取本地文件路径，防 LFI。
			CAFile:              *caFile,
			TimeoutMS:           *timeoutMS,
		},
		Limits:       contract.LimitsConfig{TimeoutMS: *timeoutMS},
		CacheKeyMode: contract.CacheKeyMode(*cacheKeyMode),
		EnableEngine: *enableEngine,
	}
	disp, err := bridge.New(cfg)
	if err != nil {
		return err
	}
	defer disp.Close()

	var (
		listener net.Listener
		sockPath string
	)
	if isUnix {
		sockPath = strings.TrimPrefix(*listen, "unix://")
		if strings.TrimSpace(sockPath) == "" {
			return errors.New("unix:// 监听路径不能为空")
		}
		if info, statErr := os.Stat(sockPath); statErr == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return fmt.Errorf("目标路径 %s 已存在且不是套接字文件", sockPath)
			}
			_ = os.Remove(sockPath)
		}
		listener, err = net.Listen("unix", sockPath)
		if err != nil {
			return fmt.Errorf("监听 Unix 套接字失败: %w", err)
		}
		_ = os.Chmod(sockPath, 0600)
		defer os.Remove(sockPath)
	} else {
		listener, err = net.Listen("tcp", *listen)
		if err != nil {
			return fmt.Errorf("监听 TCP 地址失败: %w", err)
		}
	}
	defer listener.Close()

	server := &http.Server{
		Handler:           newHTTPHandler(disp, httpHandlerOptions{BearerToken: token, MaxBodyBytes: *maxBodyBytes}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		fmt.Fprintf(stdout, "tiku-bridge 已启动，监听 %s\n", *listen)
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		disp.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	case serveErr := <-errCh:
		return serveErr
	}
}

func validateCLINetworkPolicy(policy contract.NetworkPolicy) error {
	switch policy {
	case contract.NetworkPolicyServerStrict, contract.NetworkPolicyServerLocalTest, contract.NetworkPolicyClientSystem:
		return nil
	default:
		return fmt.Errorf("命令行不支持网络策略 %q（支持 server_strict / server_local_test / client_system）", policy)
	}
}

func runStdioCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(stderr)
	networkPolicy := fs.String("network-policy", string(contract.NetworkPolicyClientSystem), "上游网络策略：client_system / server_strict / server_local_test")
	allowLoopback := fs.Bool("allow-loopback", false, "允许访问回环地址上游")
	allowFakeIP := fs.Bool("allow-fake-ip", false, "允许访问 198.18.0.0/15 TUN Fake-IP")
	allowLocalFileMedia := fs.Bool("allow-local-file-media", false, "允许读取本地文件媒体路径（仅限受信任桌面/移动端沙箱子进程）")
	caFile := fs.String("ca-file", "", "可选上游自定义根证书 PEM 文件路径")
	timeoutMS := fs.Int64("timeout-ms", contract.DefaultTimeoutMS, "单次上游调用超时（毫秒）")
	maxLineBytes := fs.Int64("max-line-bytes", defaultMaxBodyBytes, "单行 JSON-Envelope 最大字节数")
	maxConcurrency := fs.Int("max-concurrency", 8, "并发处理上限")
	enableEngine := fs.Bool("enable-engine", false, "启用可选有状态内存 Engine")
	cacheKeyMode := fs.String("cache-key-mode", string(contract.CacheKeyModeV2), "缓存键规范版本：v2 或 v1")
	if err := fs.Parse(args); err != nil {
		return err
	}

	policy := contract.NetworkPolicy(strings.TrimSpace(*networkPolicy))
	if err := validateCLINetworkPolicy(policy); err != nil {
		return err
	}

	cfg := contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy:       policy,
			AllowLoopback:       *allowLoopback,
			AllowFakeIP:         *allowFakeIP,
			AllowLocalFileMedia: *allowLocalFileMedia,
			CAFile:              *caFile,
			TimeoutMS:           *timeoutMS,
		},
		Limits:       contract.LimitsConfig{TimeoutMS: *timeoutMS},
		CacheKeyMode: contract.CacheKeyMode(*cacheKeyMode),
		EnableEngine: *enableEngine,
	}
	disp, err := bridge.New(cfg)
	if err != nil {
		return err
	}
	defer disp.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		disp.Close()
	}()

	return serveStdio(ctx, disp, stdin, stdout, stdioOptions{
		MaxLineBytes:   *maxLineBytes,
		MaxConcurrency: *maxConcurrency,
	})
}
