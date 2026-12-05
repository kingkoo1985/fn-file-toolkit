import { fileURLToPath, URL } from "node:url";
import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import Components from "unplugin-vue-components/vite";
import { ElementPlusResolver } from "unplugin-vue-components/resolvers";

// base 必须是网关前缀 /app/fn-file-toolkit/（与 ui/config 的 gatewayPrefix 一致），保证产物资源路径在 fnOS 网关下可访问；outDir 直出 app/www 供 build_fpk.py 打包
export default defineConfig({
  base: "/app/fn-file-toolkit/",
  plugins: [vue(), Components({ resolvers: [ElementPlusResolver()] })],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  build: { outDir: "../app/www", emptyOutDir: true },
});
