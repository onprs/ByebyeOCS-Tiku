// Flutter / Dart 通过 dart:ffi 绑定 libtiku C-ABI 原生库的最小参考封装。
//
// 实际移动端应用中，应将 invoke() 放入独立 Isolate（如 Isolate.run）执行，
// 避免阻塞 UI 主线程；页面关闭或用户中止时在任意线程直接调用 cancel(callId)。

import 'dart:convert';
import 'dart:ffi';
import 'dart:io';

import 'package:ffi/ffi.dart';

typedef _TikuAbiVersionC = Uint32 Function();
typedef _TikuAbiVersionDart = int Function();

typedef _TikuRuntimeNewC = Uint64 Function(
  Pointer<Utf8> cfg,
  IntPtr cfgLen,
  Pointer<Pointer<Utf8>> errOut,
  Pointer<IntPtr> errLen,
);
typedef _TikuRuntimeNewDart = int Function(
  Pointer<Utf8> cfg,
  int cfgLen,
  Pointer<Pointer<Utf8>> errOut,
  Pointer<IntPtr> errLen,
);

typedef _TikuRuntimeFreeC = Void Function(Uint64 handle);
typedef _TikuRuntimeFreeDart = void Function(int handle);

typedef _TikuInvokeC = Int32 Function(
  Uint64 handle,
  Pointer<Utf8> req,
  IntPtr reqLen,
  Pointer<Pointer<Utf8>> respOut,
  Pointer<IntPtr> respLen,
);
typedef _TikuInvokeDart = int Function(
  int handle,
  Pointer<Utf8> req,
  int reqLen,
  Pointer<Pointer<Utf8>> respOut,
  Pointer<IntPtr> respLen,
);

typedef _TikuCancelC = Int32 Function(
  Uint64 handle,
  Pointer<Utf8> callId,
  IntPtr callIdLen,
);
typedef _TikuCancelDart = int Function(
  int handle,
  Pointer<Utf8> callId,
  int callIdLen,
);

typedef _TikuBytesFreeC = Void Function(Pointer<Utf8> ptr);
typedef _TikuBytesFreeDart = void Function(Pointer<Utf8> ptr);

class TikuNativeBridge {
  late final DynamicLibrary _lib;
  late final _TikuAbiVersionDart _abiVersion;
  late final _TikuRuntimeNewDart _runtimeNew;
  late final _TikuRuntimeFreeDart _runtimeFree;
  late final _TikuInvokeDart _invoke;
  late final _TikuCancelDart _cancel;
  late final _TikuBytesFreeDart _bytesFree;
  int _handle = 0;

  TikuNativeBridge({DynamicLibrary? library, Map<String, dynamic>? config}) {
    _lib = library ?? _openDefaultLibrary();
    _abiVersion = _lib.lookupFunction<_TikuAbiVersionC, _TikuAbiVersionDart>('tiku_abi_version');
    _runtimeNew = _lib.lookupFunction<_TikuRuntimeNewC, _TikuRuntimeNewDart>('tiku_runtime_new');
    _runtimeFree = _lib.lookupFunction<_TikuRuntimeFreeC, _TikuRuntimeFreeDart>('tiku_runtime_free');
    _invoke = _lib.lookupFunction<_TikuInvokeC, _TikuInvokeDart>('tiku_invoke');
    _cancel = _lib.lookupFunction<_TikuCancelC, _TikuCancelDart>('tiku_cancel');
    _bytesFree = _lib.lookupFunction<_TikuBytesFreeC, _TikuBytesFreeDart>('tiku_bytes_free');

    final cfgJson = jsonEncode(config ??
        {
          'client': {'network_policy': 'client_system'},
        });
    final cfgBytes = utf8.encode(cfgJson);
    final cfgPtr = cfgJson.toNativeUtf8();
    final errOut = calloc<Pointer<Utf8>>();
    final errLen = calloc<IntPtr>();
    try {
      _handle = _runtimeNew(cfgPtr, cfgBytes.length, errOut, errLen);
      if (_handle == 0) {
        final msg = errOut.value != nullptr ? errOut.value.toDartString(length: errLen.value) : 'unknown error';
        if (errOut.value != nullptr) {
          _bytesFree(errOut.value);
        }
        throw StateError('tiku_runtime_new failed: $msg');
      }
    } finally {
      calloc.free(cfgPtr);
      calloc.free(errOut);
      calloc.free(errLen);
    }
  }

  int get abiVersion => _abiVersion();

  Map<String, dynamic> invoke(Map<String, dynamic> envelope) {
    final raw = jsonEncode(envelope);
    final bytes = utf8.encode(raw);
    final reqPtr = raw.toNativeUtf8();
    final respOut = calloc<Pointer<Utf8>>();
    final respLen = calloc<IntPtr>();
    try {
      final rc = _invoke(_handle, reqPtr, bytes.length, respOut, respLen);
      if (rc != 0) {
        throw StateError('tiku_invoke failed with code $rc');
      }
      final respJson = respOut.value.toDartString(length: respLen.value);
      _bytesFree(respOut.value);
      return jsonDecode(respJson) as Map<String, dynamic>;
    } finally {
      calloc.free(reqPtr);
      calloc.free(respOut);
      calloc.free(respLen);
    }
  }

  bool cancel(String callId) {
    final bytes = utf8.encode(callId);
    final ptr = callId.toNativeUtf8();
    try {
      return _cancel(_handle, ptr, bytes.length) == 1;
    } finally {
      calloc.free(ptr);
    }
  }

  void dispose() {
    if (_handle != 0) {
      _runtimeFree(_handle);
      _handle = 0;
    }
  }

  static DynamicLibrary _openDefaultLibrary() {
    if (Platform.isIOS) {
      return DynamicLibrary.process();
    }
    if (Platform.isAndroid || Platform.isLinux) {
      return DynamicLibrary.open('libtiku.so');
    }
    if (Platform.isMacOS) {
      return DynamicLibrary.open('libtiku.dylib');
    }
    if (Platform.isWindows) {
      return DynamicLibrary.open('libtiku.dll');
    }
    throw UnsupportedError('Unsupported platform: ${Platform.operatingSystem}');
  }
}
