#!/usr/bin/env node
// Records demo.gif for the README from the real console with its sample data.
//
//   make build && node hack/demo-gif.cjs [out.gif]
//
// Needs ffmpeg and Playwright with Chromium. PLAYWRIGHT is the path of the
// playwright module and CHROMIUM the browser binary, if they are not found.
const { chromium } = require(process.env.PLAYWRIGHT || "playwright");
const { execFileSync, spawn } = require("child_process");
const fs = require("fs"), os = require("os"), path = require("path");

const FPS = 12, W = 1200, H = 760, PORT = 18097;
const out = path.resolve(process.argv[2] || path.join(__dirname, "..", "demo.gif"));
const dir = fs.mkdtempSync(path.join(os.tmpdir(), "kt-gif-"));

(async () => {
  const srv = spawn(path.join(__dirname, "..", "bin", "kubetective"), ["serve", "--demo", "--listen", `127.0.0.1:${PORT}`], { stdio: "ignore", env: { ...process.env, KUBETECTIVE_HOME: dir } });
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM || undefined });
  try {
    const page = await browser.newPage({ viewport: { width: W, height: H }, colorScheme: "dark" });
    await new Promise((r) => setTimeout(r, 1500));
    await page.goto(`http://127.0.0.1:${PORT}/`);
    await page.waitForSelector(".entry, [data-cite], .cite");
    await page.evaluate(() => {
      const c = document.createElement("div");
      c.id = "cur";
      c.style.cssText = "position:fixed;z-index:9999;left:0;top:0;width:22px;height:22px;pointer-events:none;margin:-2px 0 0 -2px";
      c.innerHTML = '<svg viewBox="0 0 22 22"><path d="M3 2l15 9-7 1.5L7.5 19z" fill="#fff" stroke="#111" stroke-width="1.4"/></svg>';
      document.body.append(c);
    });
    let n = 0, x = 760, y = 420;
    const shot = () => page.screenshot({ path: path.join(dir, `f${String(n++).padStart(4, "0")}.png`) });
    const put = () => page.evaluate(([a, b]) => { document.getElementById("cur").style.transform = `translate(${a}px,${b}px)`; }, [x, y]);
    const hold = async (s) => { for (let i = 0; i < s * FPS; i++) await shot(); };
    const move = async (tx, ty, s) => {
      const [sx, sy] = [x, y], k = Math.round(s * FPS);
      for (let i = 1; i <= k; i++) {
        const t = i / k, e = t * t * (3 - 2 * t);
        x = sx + (tx - sx) * e; y = sy + (ty - sy) * e;
        await put(); await page.mouse.move(x, y); await shot();
      }
    };
    const click = async (text, s) => {
      const el = page.getByText(text).first();
      await el.scrollIntoViewIfNeeded();
      const b = await el.boundingBox();
      await move(b.x + Math.min(b.width / 2, 120), b.y + b.height / 2, s);
      await page.mouse.down(); await page.mouse.up();
    };
    const scroll = async (dy, s) => {
      const k = Math.round(s * FPS);
      for (let i = 0; i < k; i++) { await page.mouse.wheel(0, dy / k); await page.waitForTimeout(30); await shot(); }
    };
    await put();
    await hold(2.2);
    await scroll(330, 0.9);
    await click("the diff explains the failure", 0.8);
    await hold(3);
    await click(/^Next$/, 0.7);
    await hold(2.2);
    await click("Upstream dependency", 1);
    await hold(2.2);
    execFileSync("ffmpeg", ["-y", "-loglevel", "error", "-framerate", String(FPS), "-i", path.join(dir, "f%04d.png"), "-vf",
      "split[a][b];[a]palettegen=max_colors=96:stats_mode=full[p];[b][p]paletteuse=dither=none:diff_mode=rectangle", out]);
    console.log(out, `${(fs.statSync(out).size / 1e6).toFixed(2)} MB`, `${(n / FPS).toFixed(1)} s`, "frames in", dir);
  } finally {
    await browser.close();
    srv.kill();
  }
})().catch((e) => { console.error(e); process.exit(1); });
