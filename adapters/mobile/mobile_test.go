package tikumobile

import (
	"encoding/json"
	"testing"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

func TestMobileRuntimeDefaultClientSystemPolicy(t *testing.T) {
	rt, err := NewRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	if ABIVersion() != int(contract.ABIVersion) {
		t.Fatalf("ABIVersion 异常: %d", ABIVersion())
	}
	raw := rt.Invoke(`{"api_version":"v1","call_id":"m1","method":"meta.info"}`)
	var resp struct {
		OK   bool              `json:"ok"`
		Data contract.MetaInfo `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil || !resp.OK {
		t.Fatalf("mobile Invoke 失败: %s err=%v", raw, err)
	}
	if resp.Data.NetworkPolicy != string(contract.NetworkPolicyClientSystem) {
		t.Fatalf("移动端默认网络策略应为 client_system，得到 %q", resp.Data.NetworkPolicy)
	}
}
