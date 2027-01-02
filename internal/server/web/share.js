/* 「换设备打开」公共脚本:列表页与详情页共用,经 /assets/share.js 提供。
 *
 * 打开底部面板(样式沿用候选页 #panel 的形态,桌面端居中限宽),对每个
 * 非本机地址展示用途、完整地址、复制按钮与二维码;地址来自 /api/addresses
 * 的实时枚举,换 Wi-Fi 后重新打开就是新地址。复制在 http 非安全上下文
 * 没有 navigator.clipboard,故带 execCommand 兜底。
 *
 * 入口按钮 .mockit-share-entry 的样式在两个页面里静态写好(首屏即生效,
 * 点开面板前后布局不跳);本脚本只懒注入面板自身的样式。 */
(function(){
'use strict';

var CSS = ''
  + '#share-backdrop{position:fixed;inset:0;z-index:30;background:rgba(0,0,0,.5)}'
  /* 面板纵向弹性:内容超高时在面板内滚动,关闭按钮固定在面板底部,
     小屏上始终可见;二维码宽度也按视口收窄,不超出 390px 小屏。 */
  + '#share-panel{'
  + 'position:fixed;left:0;right:0;bottom:0;z-index:31;max-height:82vh;'
  + 'display:flex;flex-direction:column;overflow:hidden;'
  + 'background:var(--surface,#171b22);border:1px solid var(--border,#2a303c);border-bottom:0;'
  + 'border-radius:14px 14px 0 0;padding:14px 14px 0;}'
  + '#share-head{flex:none}'
  + '#share-body{flex:1 1 auto;min-height:0;overflow:auto;padding:0 0 14px}'
  + '@media (min-width:720px){'
  + '#share-panel{left:50%;right:auto;bottom:24px;transform:translateX(-50%);'
  + 'width:560px;max-width:calc(100vw - 48px);border:1px solid var(--border,#2a303c);border-radius:14px;}}'
  + '#share-panel h2{font-size:16px;margin:0 0 2px}'
  + '#share-sub{color:var(--dim,#9aa3b2);font-size:13px;margin:0 0 10px}'
  + '#share-tabs{display:flex;gap:8px;overflow-x:auto;padding:2px;margin:0 0 10px}'
  + '.share-tab{flex:none;height:32px;padding:0 14px;display:flex;align-items:center;'
  + 'border-radius:999px;background:var(--surface2,#1f242e);border:1px solid var(--border,#2a303c);'
  + 'color:var(--dim,#9aa3b2);font-size:14px;user-select:none;}'
  + '.share-tab.cur{background:var(--accent,#4f8cff);border-color:var(--accent,#4f8cff);color:#fff;font-weight:600}'
  + '.share-kind{font-weight:600;margin:0 0 2px}'
  + '.share-hint{color:var(--dim,#9aa3b2);font-size:13px;margin:0 0 10px}'
  + '.share-url-row{display:flex;gap:8px;align-items:stretch;margin:0 0 12px}'
  + '.share-url{flex:1;min-width:0;display:flex;align-items:center;'
  + 'background:var(--surface2,#1f242e);border:1px solid var(--border,#2a303c);border-radius:8px;'
  + 'padding:9px 10px;color:var(--text,#e8eaee);font-size:14px;word-break:break-all;}'
  + '.share-copy{flex:none;background:var(--accent,#4f8cff);color:#fff;border:0;border-radius:8px;'
  + 'padding:9px 16px;font-weight:600;user-select:none;}'
  + '.share-copy:active{opacity:.85}'
  + '.share-copy[disabled]{opacity:.45;cursor:default}'
  + '.share-qr{display:block;width:min(240px,calc(100vw - 72px));height:auto;background:#fff;border-radius:8px;margin:0 auto}'
  + '.share-qr-err{color:var(--dim,#9aa3b2);font-size:13px;text-align:center;margin:16px 0}'
  + '#share-close{display:block;flex:none;width:100%;margin:0 0 calc(14px + env(safe-area-inset-bottom));'
  + 'background:var(--surface2,#1f242e);color:var(--dim,#9aa3b2);'
  + 'border:1px solid var(--border,#2a303c);border-radius:8px;padding:10px 16px;}'
  + '#share-toast{position:fixed;left:50%;bottom:calc(28px + env(safe-area-inset-bottom));'
  + 'transform:translateX(-50%);background:rgba(0,0,0,.82);color:#fff;border-radius:8px;'
  + 'padding:8px 14px;font-size:14px;pointer-events:none;z-index:40;}';

var built = false, addresses = [], current = 0, path = '/';

function esc(s){
  return String(s == null ? '' : s).replace(/[&<>"']/g, function(c){
    return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c];
  });
}

function build(){
  if (built) return;
  built = true;
  var style = document.createElement('style');
  style.textContent = CSS;
  document.head.appendChild(style);

  var backdrop = document.createElement('div');
  backdrop.id = 'share-backdrop';
  backdrop.hidden = true;

  var panel = document.createElement('div');
  panel.id = 'share-panel';
  panel.hidden = true;
  panel.setAttribute('role', 'dialog');
  panel.setAttribute('aria-label', '换设备打开');
  panel.innerHTML = ''
    + '<div id="share-head">'
    + '<h2>换设备打开</h2>'
    + '<p id="share-sub">用手机扫码,或把链接复制到别的设备</p>'
    + '<div id="share-tabs"></div>'
    + '</div>'
    + '<div id="share-body"></div>'
    + '<button type="button" id="share-close">关闭</button>';
  document.body.appendChild(backdrop);
  document.body.appendChild(panel);

  var toastEl = document.createElement('div');
  toastEl.id = 'share-toast';
  toastEl.hidden = true;
  document.body.appendChild(toastEl);

  backdrop.addEventListener('click', closePanel);
  document.getElementById('share-close').addEventListener('click', closePanel);
  document.getElementById('share-tabs').addEventListener('click', function(e){
    var tab = e.target.closest('.share-tab');
    if (!tab) return;
    current = parseInt(tab.getAttribute('data-i'), 10) || 0;
    renderTabs();
    renderBody();
  });
  document.getElementById('share-body').addEventListener('click', function(e){
    var btn = e.target.closest('.share-copy');
    if (!btn) return;
    copyText(btn.getAttribute('data-copy'));
  });
  document.addEventListener('keydown', function(e){
    if (e.key === 'Escape') closePanel();
  });
}

function toast(msg){
  var t = document.getElementById('share-toast');
  if (!t) return;
  t.textContent = msg;
  t.hidden = false;
  setTimeout(function(){ t.hidden = true; }, 1800);
}

/* 优先 navigator.clipboard(需安全上下文);http 下没有,退回
   textarea + execCommand 的兜底;两条路都失败时提示用户手动复制。 */
function copyText(text, onDone){
  function done(ok){
    if (onDone) { onDone(ok); return; }
    toast(ok ? '已复制' : '复制失败,请长按或选中地址手动复制');
  }
  function fallback(){
    try {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.top = '-1000px';
      document.body.appendChild(ta);
      ta.select();
      if (ta.setSelectionRange) ta.setSelectionRange(0, text.length);
      var ok = document.execCommand('copy');
      document.body.removeChild(ta);
      done(ok);
    } catch (e) {
      done(false);
    }
  }
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(text).then(function(){ done(true); }, fallback);
  } else {
    fallback();
  }
}

/* 本机地址当前设备就在用,面板只列非本机地址;全都没有时说明这台电脑
   没连局域网,别的设备暂时打不开。 */
function remoteAddresses(list){
  var out = [];
  for (var i = 0; i < list.length; i++) {
    if (list[i].kind !== 'local') out.push(list[i]);
  }
  return out;
}

function openPanel(targetPath){
  path = targetPath || '/';
  build();
  document.getElementById('share-backdrop').hidden = false;
  document.getElementById('share-panel').hidden = false;
  var body = document.getElementById('share-body');
  body.innerHTML = '<p class="share-qr-err">正在获取可用地址…</p>';
  document.getElementById('share-tabs').innerHTML = '';

  fetch('/api/addresses')
    .then(function(r){ if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
    .then(function(list){
      addresses = remoteAddresses(list || []);
      /* 默认选中局域网:多数场景手机与电脑同一 Wi-Fi,最可能直接打开 */
      current = 0;
      for (var i = 0; i < addresses.length; i++) {
        if (addresses[i].kind === 'lan') { current = i; break; }
      }
      renderTabs();
      renderBody();
    })
    .catch(function(){
      body.innerHTML = '<p class="share-qr-err">获取可用地址失败,请稍后重试</p>';
    });
}

function closePanel(){
  var backdrop = document.getElementById('share-backdrop');
  var panel = document.getElementById('share-panel');
  if (backdrop) backdrop.hidden = true;
  if (panel) panel.hidden = true;
}

function renderTabs(){
  var tabs = document.getElementById('share-tabs');
  /* 只有一个地址时不显示标签页 */
  if (addresses.length < 2) {
    tabs.innerHTML = '';
    tabs.hidden = true;
    return;
  }
  tabs.hidden = false;
  var html = '';
  for (var i = 0; i < addresses.length; i++) {
    html += '<button type="button" class="share-tab' + (i === current ? ' cur' : '') + '"'
      + ' data-i="' + i + '">' + esc(addresses[i].label) + '</button>';
  }
  tabs.innerHTML = html;
}

function renderBody(){
  var body = document.getElementById('share-body');
  if (!addresses.length) {
    body.innerHTML = '<p class="share-qr-err">这台电脑没有连接局域网,其他设备暂时打不开</p>';
    return;
  }
  var a = addresses[current] || addresses[0];
  var full = a.base_url + (path === '/' ? '/' : path);
  var qrURL = '/api/qr?u=' + encodeURIComponent(full);
  /* 多地址时标签页已给出名称,正文不再重复一遍;单地址时正文补名称。 */
  var kind = addresses.length < 2 ? '<p class="share-kind">' + esc(a.label) + '</p>' : '';
  body.innerHTML = ''
    + kind
    + '<p class="share-hint">' + esc(a.hint) + '</p>'
    + '<div class="share-url-row">'
    + '<span class="share-url">' + esc(full) + '</span>'
    + '<button type="button" class="share-copy" data-copy="' + esc(full) + '">复制</button>'
    + '</div>'
    + '<img class="share-qr" src="' + esc(qrURL) + '" alt="扫码打开">'
    + '<p class="share-qr-err" id="share-qr-err" hidden>二维码加载失败,可手动输入上方地址</p>';
  var img = body.querySelector('.share-qr');
  var err = document.getElementById('share-qr-err');
  img.onerror = function(){ err.hidden = false; img.hidden = true; };
}

/* 页面入口:按钮带 data-share-path;不带的默认指向首页 / */
document.addEventListener('click', function(e){
  var btn = e.target.closest('.mockit-share-entry');
  if (!btn) return;
  openPanel(btn.getAttribute('data-share-path') || '/');
});

window.mockitShare = openPanel;
/* 列表页空态的示例句复用同一份复制实现 */
window.mockitCopy = copyText;
})();
