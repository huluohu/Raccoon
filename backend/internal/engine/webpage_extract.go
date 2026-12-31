package engine

// webpage_extract.go：渲染后 DOM 的正文提取与页面状态探针（浏览器内 JS）。
//
// 不引入 Readability/Defuddle 的完整库：它们要么 AGPL 风险要么要 Node 构建链。
// 这里是一段自研的轻量提取：选正文容器（article/main/文本密度最高块）→
// 克隆后剔除导航/页脚/侧栏/脚本 → DOM 走查转 Markdown。
// 目标是「干净可读」而非像素级还原，版式保真由单 HTML 产物负责。

// pageProbeJS 返回页面状态：等待判定、验证页检测、登录墙提示共用。
const pageProbeJS = `(() => {
  const text = (document.body && document.body.innerText) || '';
  const imgs = Array.from(document.images || []);
  return {
    title: document.title || '',
    url: location.href,
    readyState: document.readyState,
    textLen: text.length,
    height: Math.max(document.documentElement.scrollHeight, document.body ? document.body.scrollHeight : 0),
    imgTotal: imgs.length,
    imgLoaded: imgs.filter(i => i.complete).length,
    hasPassword: !!document.querySelector('input[type="password"]'),
    videoCount: document.querySelectorAll('video').length,
    bodyHead: text.slice(0, 2000)
  };
})()`

// cleanupJS 关弹窗/遮罩、固定定位层转静态（截图与存档都不该被遮罩盖住），
// 并把懒加载图片的 data-src 落到 src（滚动没触发到的兜底）。
const cleanupJS = `(() => {
  const kill = [
    '[class*="cookie"]', '[id*="cookie"]', '[class*="consent"]',
    '[class*="popup"]', '[class*="modal"]', '[class*="overlay"]',
    '[class*="subscribe"]', '[class*="newsletter"]', '[id*="paywall"]'
  ];
  let removed = 0;
  for (const sel of kill) {
    document.querySelectorAll(sel).forEach(el => {
      const r = el.getBoundingClientRect();
      const style = getComputedStyle(el);
      // 只删浮层形态的（fixed/absolute 且盖住大面积），正文里带 cookie 字样的段落不动
      if ((style.position === 'fixed' || style.position === 'absolute') &&
          r.width > innerWidth * 0.4 && r.height > 80) {
        el.remove(); removed++;
      }
    });
  }
  document.querySelectorAll('img').forEach(img => {
    const lazy = img.getAttribute('data-src') || img.getAttribute('data-original') ||
                 img.getAttribute('data-lazy-src');
    if (lazy && (!img.src || img.src.startsWith('data:'))) img.src = lazy;
    img.removeAttribute('loading');
  });
  // 恢复被弹窗锁住的滚动
  document.documentElement.style.overflow = '';
  if (document.body) document.body.style.overflow = '';
  return removed;
})()`

// scrollStepJS 滚一屏，返回是否到底。
const scrollStepJS = `(() => {
  const before = scrollY;
  scrollBy(0, Math.floor(innerHeight * 0.9));
  const maxY = Math.max(document.documentElement.scrollHeight, document.body.scrollHeight) - innerHeight;
  return { y: scrollY, maxY, atBottom: scrollY >= maxY - 4 || scrollY === before };
})()`

// extractMarkdownJS 正文提取 → Markdown。返回 {title, markdown, textLen}。
const extractMarkdownJS = `(() => {
  const drop = 'script,style,noscript,nav,header,footer,aside,form,button,' +
    '[role="navigation"],[role="banner"],[role="contentinfo"],[aria-hidden="true"]';
  function textLen(el) { return (el.innerText || '').trim().length; }
  function pickRoot() {
    const candidates = Array.from(document.querySelectorAll(
      'article, main, [role="main"], .article, .post, .content, #content, .entry'));
    let best = null, bestScore = 0;
    for (const el of candidates) {
      const len = textLen(el);
      // 链接密度惩罚：导航块链接多、正文链接少
      const links = el.querySelectorAll('a').length;
      const score = len / (1 + links * 0.15);
      if (score > bestScore) { bestScore = score; best = el; }
    }
    if (best && textLen(best) > 200) return best;
    return document.body;
  }
  const root = pickRoot().cloneNode(true);
  root.querySelectorAll(drop).forEach(el => el.remove());

  const lines = [];
  function inline(node) {
    let out = '';
    node.childNodes.forEach(n => {
      if (n.nodeType === 3) { out += n.textContent.replace(/\s+/g, ' '); return; }
      if (n.nodeType !== 1) return;
      const tag = n.tagName.toLowerCase();
      if (tag === 'br') { out += '\n'; return; }
      if (tag === 'img') {
        const src = n.currentSrc || n.src || n.getAttribute('data-src') || '';
        if (src && !src.startsWith('data:')) out += '![' + (n.alt || '') + '](' + src + ')';
        return;
      }
      const inner = inline(n);
      if (tag === 'a') {
        const href = n.href || '';
        out += (href && inner.trim()) ? '[' + inner.trim() + '](' + href + ')' : inner;
      } else if (tag === 'strong' || tag === 'b') out += '**' + inner + '**';
      else if (tag === 'em' || tag === 'i') out += '*' + inner + '*';
      else if (tag === 'code') out += String.fromCharCode(96) + inner + String.fromCharCode(96);
      else out += inner;
    });
    return out;
  }
  function walk(node, depth) {
    node.childNodes.forEach(n => {
      if (n.nodeType === 3) {
        const t = n.textContent.trim();
        if (t && depth === 0) lines.push(t, '');
        return;
      }
      if (n.nodeType !== 1) return;
      const tag = n.tagName.toLowerCase();
      if (/^h[1-6]$/.test(tag)) {
        lines.push('#'.repeat(Number(tag[1])) + ' ' + inline(n).trim(), '');
      } else if (tag === 'p') {
        const t = inline(n).trim();
        if (t) lines.push(t, '');
      } else if (tag === 'li') {
        const t = inline(n).trim();
        if (t) lines.push('- ' + t);
      } else if (tag === 'blockquote') {
        const t = inline(n).trim();
        if (t) lines.push('> ' + t.replace(/\n/g, '\n> '), '');
      } else if (tag === 'pre') {
        const fence = String.fromCharCode(96).repeat(3);
        lines.push(fence, n.textContent.replace(/\n+$/, ''), fence, '');
      } else if (tag === 'img') {
        const src = n.currentSrc || n.src || n.getAttribute('data-src') || '';
        if (src && !src.startsWith('data:')) lines.push('![' + (n.alt || '') + '](' + src + ')', '');
      } else if (tag === 'figure') {
        walk(n, depth + 1);
        const cap = n.querySelector('figcaption');
        if (cap && cap.textContent.trim()) lines.push('*' + cap.textContent.trim() + '*', '');
      } else if (tag === 'table') {
        n.querySelectorAll('tr').forEach(tr => {
          const cells = Array.from(tr.querySelectorAll('th,td'))
            .map(c => inline(c).trim().replace(/\|/g, '\\|'));
          if (cells.length) lines.push('| ' + cells.join(' | ') + ' |');
        });
        lines.push('');
      } else if (tag === 'hr') {
        lines.push('---', '');
      } else {
        walk(n, depth + 1);
      }
    });
  }
  walk(root, 0);
  const md = lines.join('\n').replace(/\n{3,}/g, '\n\n').trim();
  return { title: document.title || '', markdown: md, textLen: md.length };
})()`

// resourceListJS 列出页面资源（图片/CSS/字体/视频封面），供上限检查。
const resourceListJS = `(() => {
  const urls = new Set();
  document.querySelectorAll('img[src], source[src], video[poster], link[rel="stylesheet"][href]')
    .forEach(el => {
      const u = el.currentSrc || el.src || el.href || el.getAttribute('poster') || '';
      if (u && /^https?:/.test(u)) urls.add(u);
    });
  return Array.from(urls);
})()`

// neutralizeResourcesJS 把超限资源在 DOM 里换成原链接占位（保留可点回原站），
// 入参是 JSON 数组字符串。返回处理个数。
const neutralizeResourcesJS = `(blocked) => {
  let n = 0;
  document.querySelectorAll('img, source, link[rel="stylesheet"]').forEach(el => {
    const u = el.currentSrc || el.src || el.href || '';
    if (blocked.includes(u)) {
      el.setAttribute('data-raccoon-skipped', u);
      if (el.tagName === 'IMG') {
        el.removeAttribute('srcset');
        el.src = 'data:image/svg+xml;utf8,' + encodeURIComponent(
          '<svg xmlns="http://www.w3.org/2000/svg" width="640" height="120">' +
          '<rect width="100%" height="100%" fill="#eee"/>' +
          '<text x="12" y="64" font-size="16" fill="#666">图片过大未内嵌，原文见源站</text></svg>');
      } else {
        el.remove();
      }
      n++;
    }
  });
  return n;
}`
