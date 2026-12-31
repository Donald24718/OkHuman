// Package webui 把界面上服务的文件嵌进二进制（2026-12-31 主人定：生产目录只留
// 二进制与运行时真需要的东西）。嵌入后 <运行目录>/webui/ 不再被读，页面与二进制
// 不可能各说一套——换二进制的 sha 就完整代表了界面行为。
//
// 只嵌真发出去的那三个（见 server.webuiOpenPaths）；同目录的 *.mjs / *.cjs 是 node 测试，
// 不嵌。新增静态资源要同时进下面的 //go:embed 和 webuiOpenPaths：漏了前者，
// TestWebuiAssetsEmbedded 在测试期红（漏了后者，TestWebuiPathsStayOpen 在请求期红）。
package webui

import "embed"

//go:embed index.html marked.min.js sanitize.js
var FS embed.FS
