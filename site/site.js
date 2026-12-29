// Copy button on every code block. The page works without this file.
document.querySelectorAll('pre').forEach(function (pre) {
  var box = document.createElement('div');
  box.className = 'code';
  pre.replaceWith(box);
  var btn = document.createElement('button');
  btn.className = 'copy';
  btn.type = 'button';
  btn.textContent = 'Copy';
  btn.addEventListener('click', function () {
    var code = pre.querySelector('code');
    navigator.clipboard.writeText((code ? code.innerText : pre.innerText).trim()).then(function () {
      btn.textContent = 'Copied';
      setTimeout(function () { btn.textContent = 'Copy'; }, 1500);
    });
  });
  box.append(pre, btn);
});

// Mark the section being read in the contents.
(function () {
  var links = {};
  document.querySelectorAll('.toc a[href^="#"]').forEach(function (a) { links[a.hash.slice(1)] = a; });
  var parts = Object.keys(links).map(function (id) { return document.getElementById(id); }).filter(Boolean);
  if (!parts.length) return;
  var now = null, queued = false;
  function mark() {
    queued = false;
    var here = parts[0];
    parts.forEach(function (p) { if (p.getBoundingClientRect().top < 130) here = p; });
    if (innerHeight + scrollY >= document.documentElement.scrollHeight - 4) here = parts[parts.length - 1];
    if (here === now) return;
    if (now) links[now.id].removeAttribute('aria-current');
    now = here;
    var a = links[now.id], toc = a.parentNode;
    a.setAttribute('aria-current', 'true');
    if (toc.scrollWidth > toc.clientWidth) toc.scrollLeft = a.offsetLeft - 15; // the strip on small screens
  }
  addEventListener('scroll', function () { if (!queued) { queued = true; requestAnimationFrame(mark); } }, { passive: true });
  mark();
})();
