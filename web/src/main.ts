import { createApp } from "vue";
import App from "./App.vue";
import "./style.css";

// 不做视口整体缩放：曾按视口宽度对 html 设 zoom（2K/4K 屏最大化放大 UI），但 zoom 为非标准属性，
// Element Plus 的 tooltip/下拉 popper 用 getBoundingClientRect 定位，在 zoom 下坐标换算错位
//（线上窗口最大化必现弹窗飘移），已整体移除，UI 保持 1:1 固定 px 设计。

createApp(App).mount("#app");
