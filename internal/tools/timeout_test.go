package tools

import (
	"strings"
	"testing"
	"time"
)

// 工具超时可配置（2026-10-02）：配置值必须同时决定①实际执行上限
// ②注入给模型的描述文本——两者同源，不允许"配置改了描述还写死旧值"。

func TestConfigureDrivesDescription(t *testing.T) {
	Configure(30000, 5000, SearchSpec{})
	d := Specs()[0].Description
	for _, want := range []string{"前台等待 30 秒", "超 5 秒被强制终止", "会被 5 秒超时连带杀掉"} {
		if !strings.Contains(d, want) {
			t.Fatalf("描述缺 %q：%s", want, d)
		}
	}
	pd := Specs()[0].Parameters.Properties["timeout_seconds"].(map[string]interface{})["description"].(string)
	if !strings.Contains(pd, "默认 5，上限 5") {
		t.Fatalf("timeout_seconds 描述未随配置：%s", pd)
	}
}

func TestConfigureFallbackAndStability(t *testing.T) {
	for _, bad := range []int{0, -1, MaxToolTimeoutMS + 1} {
		Configure(30000, bad, SearchSpec{})
		if got := int(toolTimeoutMS.Load()); got != DefaultToolTimeoutMS {
			t.Fatalf("非法值 %d 应回落默认，得 %d", bad, got)
		}
		if !strings.Contains(Specs()[0].Description, "超 600 秒被强制终止") {
			t.Fatal("回落默认后描述应为 600 秒")
		}
	}
	// 同参数 → 逐字同文本（KV 前缀稳定的前提）
	Configure(30000, 5000, SearchSpec{})
	a := Specs()[0].Description
	Configure(30000, 5000, SearchSpec{})
	if a != Specs()[0].Description {
		t.Fatal("同配置两次生成文本不一致 → KV 前缀会漂")
	}
}

func TestConfiguredLimitKillsProcessGroup(t *testing.T) {
	Configure(30000, 2000, SearchSpec{}) // 2 秒上限
	start := time.Now()
	out, err := ExecuteTool("bash", map[string]interface{}{"command": "sleep 8; echo SHOULD_NOT_APPEAR"})
	el := time.Since(start).Seconds()
	if err != nil {
		t.Fatalf("执行不应报错：%v", err)
	}
	if el > 4.5 {
		t.Fatalf("未在配置上限附近被杀，耗时 %.1fs", el)
	}
	if strings.Contains(out, "SHOULD_NOT_APPEAR") {
		t.Fatal("命令未被终止（上限未生效）")
	}
	// 结果文本必须自报上限值与出路（模型据此选择脱离/调配置，而非盲目重试）
	if !strings.Contains(out, "超过 2 秒上限被强制终止") || !strings.Contains(out, "tools.timeout_sec") {
		t.Fatalf("超时结果未自报上限与出路：%s", out[:200])
	}
}

func TestModelCanLowerButNotRaise(t *testing.T) {
	Configure(30000, 5000, SearchSpec{})
	// 下调：1 秒
	start := time.Now()
	ExecuteTool("bash", map[string]interface{}{"command": "sleep 8", "timeout_seconds": float64(1)})
	if el := time.Since(start).Seconds(); el > 2.5 {
		t.Fatalf("timeout_seconds=1 未生效，耗时 %.1fs", el)
	}
	// 越权上调：请求 99999，配置上限 5 秒 → 必须被 clamp 到 5 秒
	start = time.Now()
	ExecuteTool("bash", map[string]interface{}{"command": "sleep 30", "timeout_seconds": float64(99999)})
	if el := time.Since(start).Seconds(); el > 8 {
		t.Fatalf("越过配置上限未被 clamp，耗时 %.1fs", el)
	}
}

// TestSpecTextStableAtLiveValues 工具描述文本锁定（2026-10-18）：描述里带超时秒数，
// 文本变一个字节 → 工具表变 → system+tools 前缀变 → 服务端 KV 前缀失效（整段重算）。
// 生产实配是 fg=30s / 总时长 60000s，这里把这两档下的逐字文本钉住：改配置单位或改
// 措辞时若不小心动了这段，测试直接红，而不是等到线上白烧一轮前缀才发现。
func TestSpecTextStableAtLiveValues(t *testing.T) {
	Configure(30*1000, 60000*1000, SearchSpec{})
	specs := Specs()
	// 2026-11-29：加了第二个元工具 state；2026-12-20 加了第三个 view_image（看图）。这张表
	// 整体在 KV 前缀里，所以三个工具的文本都要钉住，工具数量也要钉住（多一个少一个同样是前缀变化）。
	// 2026-12-20 主人定的措辞：注册对象只限导航文档（README/SKILL/PROJECT 这类母文档），
	// 满了就 remove 当下用不到的那份；不用「长期有效/一次性」这种抽象说法。
	// 五个：bash / state / view_image / capabilities + system_notice 容器（声明只为让
	// tool_call 有定义，模型不调它）。这条断言存在的理由是"加了工具却没人更新描述钉"
	// ——描述变一个字节就是 KV 前缀作废。system_notice 在最后，前面的下标不变。
	if len(specs) != 5 || specs[0].Name != "bash" || specs[1].Name != "state" || specs[2].Name != "view_image" || specs[3].Name != "capabilities" || specs[4].Name != "system_notice" {
		names := []string{}
		for _, sp := range specs {
			names = append(names, sp.Name)
		}
		t.Fatalf("工具表异常（应为 bash + state）：%v", names)
	}
	wantState := "管理「状态层」：把指定文本文件注册进上下文，并由系统持续维持它的当前版本。" +
		"add=只登记（正文要到下一次思考之前才进上下文，**这一轮我看不到它**；要现在看就用 bash cat）；此后这个文件被改动（谁改的都行），系统会在下一次思考之前自动注入新版，我不必去 cat（我自己在这一轮里用 bash 改了它也一样：下一次工具调用之前就会注入新版，我会在上下文里看到自己刚写的内容）；" +
		"remove=取消注册，此前注入的内容一律作废；list=列出当前在册文件、各自字符数与当下的上限。" +
		"只注册导航文档：`README.md` / `SKILL.md` / `PROJECT.md` 这类母文档；它们的子文档、日志、临时稿、正在改的稿子都不注册——那些按需 `cat`。" +
		"两条上限都是直接报错、不截断也不隐式淘汰：在册个数已满，就 remove 掉目前用不到的那份再加；单文件超过字符上限就拒绝注入。" +
		"path 必须是绝对路径。要读内容本身用 bash，本工具只管注册与取消。"
	if specs[1].Description != wantState {
		t.Errorf("state 描述文本变了（会毁 KV 前缀）：\n得：%s\n望：%s", specs[1].Description, wantState)
	}
	if len(specs[1].Parameters.Required) != 1 || specs[1].Parameters.Required[0] != "action" {
		t.Errorf("state 参数 Required 变了：%+v", specs[1].Parameters.Required)
	}
	wantView := "看图：把一个图片文件注入我自己的上下文（原图 native，不缩放不压质）——画面内容、构图、颜色、图里的文字我都直接读。" +
		"它读的是磁盘上当下的文件，所以我自己写的 SVG、截的图、别人落盘的附件都能看；看完要改，改的还是那个文件。" +
		"path 必须是绝对路径；只认 png / jpg / jpeg / webp / gif / bmp，上限 64 MB。" +
		"图片不在本工具返回的文本里：它作为附件并入同一条 tool 消息的 content parts，本次运行里的下一次思考就能看见。" +
		"附件与渠道送进来的图同一套机制——可被剥离（/strip-injects），压缩时只留占位，不常驻窗口。" +
		"要看的若是视频：先用 bash + ffmpeg 抽帧成图片再调本工具；音频走 ASR 插件。"
	if specs[2].Description != wantView {
		t.Errorf("view_image 描述文本变了（会毁 KV 前缀）：\n得：%s\n望：%s", specs[2].Description, wantView)
	}
	if len(specs[2].Parameters.Required) != 1 || specs[2].Parameters.Required[0] != "path" {
		t.Errorf("view_image 参数 Required 变了：%+v", specs[2].Parameters.Required)
	}
	wantNotice := "系统内部容器，禁止调用：只供系统写入心跳、后台通知、重复调用提醒等；参数只有 kind，但不要发起或重复调用 system_notice。可调用工具只有 bash、state、view_image、capabilities。" // 2026-12-27 现网改过（那次部署付了一次 KV 前缀重算）；这里同步期望，不是放松这条网
	if specs[4].Description != wantNotice {
		t.Errorf("system_notice 描述文本变了（会毁 KV 前缀）：\n得：%s\n望：%s", specs[4].Description, wantNotice)
	}
	if len(specs[4].Parameters.Required) != 0 {
		t.Errorf("system_notice 不该有必填参数：%v", specs[4].Parameters.Required)
	}
	want := "执行 bash 命令（异步并行；输出超长被截断时，全文已写入 log 文件、截断处会给出路径，用 bash 的 cat / grep / tail 抓回）。" +
		"前台等待 30 秒未完成自动转后台（你收到通知后继续干活，结果在轮内下一个工具调用间隙或下一次 run 带回来）；命令总时长超 60000 秒被强制终止（整个命令进程组）。" +
		"起长驻服务（python 服务器等）必须离开本工具的进程组，否则会被 60000 秒超时连带杀掉。默认写法（立即返回不占管道，且活得过本进程重启）：systemd-run --user --unit=<唯一名> --collect --property=StandardOutput=append:<日志> <启动命令>，之后 systemctl --user 查/停。" +
		"无 user manager（systemd-run 报 Failed to connect to bus）才退回 setsid 三件套：(setsid <启动命令> < /dev/null > <日志> 2>&1 &)——三件套缺一不可（少重定向会挂死 Wait）；setsid 只换会话不换 cgroup：本进程所在单元被重启时它连坐被杀，本进程崩溃时它成孤儿带着旧配置继续跑。" +
		"命令会先过一道静态检查（guard）：`rm -rf $d/`、`rm -rf /`、`find … -delete`（未先 -print）、`chmod/chown -R` 打到系统根、`kill 0`、`git push -f`、`> 覆盖已存在的文件`——命中就不执行，并给出更安全写法（没有绕过开关）。它只认形状，换个写法就看不见（`xargs rm`、python `shutil.rmtree`）；同理这些也不会因改写变安全，得你自己判断：`rsync --delete`、`git reset --hard`、`git clean -fdx`、`docker … --volumes`、`mkfs/dd/删卷`、改另一台机器——其中不可逆又无法预览的先问主人。" // 2026-11-08：guard 上线时加；要让模型知道拦什么/拦不住什么，不能只说「代码拦不住」
	if specs[0].Description != want {
		t.Errorf("bash 描述文本变了（会毁 KV 前缀）：\n得：%s\n望：%s", specs[0].Description, want)
	}
}
