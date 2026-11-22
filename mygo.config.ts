import { defineConfig } from "mygo-cli";

export default defineConfig({
  name: "BirdNet",
  identifier: "dev.birdnet.chat",
  version: "0.1.0",
  devUrl: "http://localhost:5173",
  devCommand: "npm run dev:web",
  buildCommand: "npm run build:web",
  frontendDist: "dist",
  bindings: "src/mygo.ts",
  out: "build",
  android: {
    // 扫描二维码添加好友需要相机权限
    permissions: ["CAMERA", "INTERNET", "ACCESS_NETWORK_STATE", "ACCESS_WIFI_STATE"],
  },
});
