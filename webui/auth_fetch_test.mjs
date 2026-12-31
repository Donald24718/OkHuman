// 页面上的 fetch 包装：每个请求必须补上 Authorization，且不能吞掉调用方自己的头。
// 不需要 jsdom——只把 index.html 里那段包装取出来求值（它同时钉住"源码页面里必须留着
// __AUTH_TOKEN__ 占位"：服务端输出页面时才把它换成真令牌）。
import fs from "node:fs";

const html = fs.readFileSync(new URL("./index.html", import.meta.url), "utf8");
const m = html.match(/const AUTH_HEADER = "Bearer __AUTH_TOKEN__";[\s\S]*?globalThis\.fetch = [^\n]+/);
if (!m) {
  console.error("页面上找不到 fetch 包装（或占位写法变了）");
  process.exit(1);
}
// "use strict" 必须是页内主脚本块的第一句：它被挤到后面，整页就退化成 sloppy 模式。
const blocks = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map((m) => m[1]);
const head = (blocks.find((b) => b.includes("AUTH_HEADER")) || "")
  .replace(/\/\*[\s\S]*?\*\//g, "").replace(/\/\/[^\n]*/g, "").trim();
if (!head.startsWith('"use strict"')) {
  console.error("页内主脚本的 use strict 不在第一句 —— 整页会变成 sloppy 模式");
  process.exit(1);
}

let sent = null;
globalThis.fetch = (u, o) => { sent = { u, o }; return { ok: true, status: 200 }; };
(0, eval)(m[0].replace("__AUTH_TOKEN__", "TOK123"));

await fetch("/config", { method: "POST", headers: { "content-type": "application/json" }, body: "{}" });
if (!sent || !sent.o.headers["Authorization"]) {
  console.error("出站请求没有 Authorization 头");
  process.exit(1);
}
if (sent.o.headers["content-type"] !== "application/json") {
  console.error("包装吞掉了调用方自己的头");
  process.exit(1);
}
await fetch("/history");
if (!sent.o.headers["Authorization"]) {
  console.error("不带 options 的调用没有 Authorization");
  process.exit(1);
}
console.log("OK webui fetch 包装：补 Authorization、保留调用方的头、无 options 也补");
