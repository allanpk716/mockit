/* mockit 三页共用的小函数:esc / fmtTime / decisionText 原先在三页各复制
   一份,文案改一处漏两处;收敛到本文件由 /assets/common.js 提供(同源
   相对路径,无外部依赖)。 */

function esc(s){
  return String(s == null ? '' : s).replace(/[&<>"']/g, function(c){
    return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c];
  });
}

function fmtTime(sec){
  if(!sec) return '';
  var d = new Date(sec * 1000);
  function p(n){ return (n < 10 ? '0' : '') + n; }
  return p(d.getMonth()+1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}

/* 裁决文案:submission 详情对象或 previous 简要对象都能喂——标签优先取
   chosen_label(previous 简要),否则在 variants 里按选中序号找;approve
   视为唯一候选 seq=1。needs_changes 追加「,要改」。 */
function decisionText(s){
  var decision = s.decision, base;
  if(decision === 'approve') base = '通过';
  else if(decision === 'reject') base = '打回';
  else if(decision === 'choose'){
    var label = s.chosen_label || '', vs = s.variants || [];
    for(var i = 0; i < vs.length; i++){
      if(vs[i].seq === s.chosen_variant){ label = vs[i].label; break; }
    }
    base = '选中 候选 ' + s.chosen_variant + '·' + label;
  } else base = '未裁决'; /* 待审/未裁的 previous 简要会走到这里 */
  if(s.needs_changes && (decision === 'approve' || decision === 'choose')) base += ',要改';
  return base;
}
