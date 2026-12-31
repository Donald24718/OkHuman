const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const html = fs.readFileSync(require('path').join(__dirname, 'index.html'), 'utf8');
let script = html.split('<script>\n')[1].split('\n</script>')[0];
script = script.split('/* ================= 启动 ================= */')[0];
const added = [];
const context = {
  console,
  window: {},
  document: { getElementById() { return null; }, createElement() { return {}; }, querySelectorAll() { return []; } },
  fetch: async () => { throw new Error('unexpected fetch'); },
  setTimeout, clearTimeout, setInterval, clearInterval,
};
vm.createContext(context);
vm.runInContext(script + `
chatAddHtml = (h) => { globalThis.__added.push(h); };
getBox = () => ({ el: { querySelectorAll: () => [] } });
globalThis.__test = { historyContent, renderHistoryEntry, roleSelector, NOTICE_KINDS, noticeCalls, noticeHtml,
  chatRoleHtml, evCard, handleChatEvent, queueItems, esc };
`, context);
context.__added = added;
const t = context.__test;
// historyContent keeps text and represents refs/images without leaking raw HTML.
const parts = [
  {type:'text', text:'工具正文'},
  {type:'inject_ref', ref:'inj-1'},
  {type:'image_url', image_url:{url:'data:image/png;base64,AA=='}},
];
assert.strictEqual(t.historyContent(parts), '工具正文\n📎 inj-1（图片 ×1）');
assert.strictEqual(t.historyContent('plain'), 'plain');
// 队列预览只预览用户消息：通知类按 kind 词表滤掉（词表与 Go 侧同一套名字）。
for (const k of ['heartbeat','bg_notice','doom_warn','doom_stop','orphan_tool','summary','state_snapshot']) {
  assert(t.NOTICE_KINDS[k], '缺 kind：' + k);
}
assert.strictEqual(t.queueItems({queued:['old']})[0].kind, 'user');
assert.strictEqual(t.roleSelector('assistant'), '.msg.bot .bubble');
assert.strictEqual(t.roleSelector('system'), '.msg.sys .bubble');
assert.strictEqual(t.roleSelector('user'), '.msg.user .bubble');
// History uses role, not text prefixes, and renders tool parts with an attachment badge.
t.renderHistoryEntry({role:'system', content:'[状态层] snapshot'});
t.renderHistoryEntry({role:'user', content:parts});
t.renderHistoryEntry({role:'assistant', content:'assistant text'});
t.renderHistoryEntry({role:'tool', tool_call_id:'call-1234567890', content:parts});
assert(added[0].includes('class="msg sys"'));
assert(added[1].includes('class="msg user"') && added[1].includes('📎 inj-1'));
assert(added[2].includes('class="msg bot"') && added[2].includes('assistant text'));
assert(added[3].includes('toolres') && added[3].includes('📎 inj-1') && added[3].includes('call-123'));
// 契约（system_notice 容器）：run_msg / user_piggyback 只承载用户消息；
// 第三方与系统的话走 tool_call/tool_result 的 system_notice 对。
added.length = 0;
t.handleChatEvent('run_msg', {message:'普通用户', kind:'user', role:'user'});
t.handleChatEvent('user_piggyback', {message:'搭车用户', msg_kind:'user', role:'user'});
assert(added[0].includes('class="msg user"'));
assert(added[1].includes('class="msg user"'));
// Badge and detail are escaped; a malicious ref cannot become HTML.
added.length = 0;
t.handleChatEvent('tool_result', {name:'view_image', call_id:'call-1234567890', content:'result', inject_refs:['x<img src=x onerror=alert(1)>']});
assert(!added[0].includes('<img src=x'));
assert(added[0].includes('&lt;img src=x onerror=alert(1)&gt;'));
const card = t.evCard('toolres', '📄', '工具返回', '<b>detail</b>', '<img src=x onerror=alert(1)>');
assert(!card.includes('<img src=x'));
assert(card.includes('&lt;b&gt;detail&lt;/b&gt;'));
console.log('WebUI JS behavior tests passed: history roles/parts, queue roles, live events, attachment badges and escaping');

// system_notice 容器：历史与实时都渲染成一行系统提示，不留 🔧 调用卡、也不出 bot 气泡。
added.length = 0;
t.renderHistoryEntry({role:'assistant', content:'', tool_calls:[{id:'sys-9', function:{name:'system_notice', arguments:'{"kind":"bg_notice"}'}}]});
t.renderHistoryEntry({role:'tool', tool_call_id:'sys-9', content:'后台跑完了'});
assert(added.length === 1, '历史里的容器只该出一行：' + added.length);
assert(added[0].includes('后台任务完成') && added[0].includes('后台跑完了'), added[0]);
assert(!added[0].includes('msg bot') && !added[0].includes('toolcall'), added[0]);
added.length = 0;
t.handleChatEvent('tool_call', {name:'system_notice', call_id:'sys-10', args:{kind:'heartbeat'}});
t.handleChatEvent('tool_result', {name:'system_notice', call_id:'sys-10', content:'心跳正文'});
assert(added.length === 1, '实时事件里的容器只该出一行：' + added.length);
assert(added[0].includes('心跳') && added[0].includes('心跳正文'), added[0]);
