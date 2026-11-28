import { installRezify } from "/dist/sw.js";

// The page tells the worker where Rezify is (tests only; apps write these in).
const params = new URL(self.location.href).searchParams;
installRezify({ appKey: params.get("appKey") ?? "pk_test_x", baseUrl: params.get("baseUrl") ?? "http://127.0.0.1:18081" });
