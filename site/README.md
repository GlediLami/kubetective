# KubeTective docs site

Static GitHub Pages site, hand-written HTML. No framework and no build step.
Served at https://gledilami.github.io/kubetective/.

| File | What |
|---|---|
| `index.html` | the docs page. Its version numbers are set by `hack/bump-version.sh` |
| `guides/`, `articles/` | one folder with an `index.html` per page |
| `style.css`, `copy.js` | shared by all pages |
| `og.png` | preview image for shared links, 1200x630 |
| `sitemap.xml` | every page. Update `lastmod` when a page changes |
| `llms.txt` | short index for AI assistants |

There is no `robots.txt` here. Crawlers read it only at the root of the domain
(`gledilami.github.io/robots.txt`), and this site is a folder below it.

## Edit

Keep `index.html` in sync with the README when features change. The text of
`articles/oomkill-to-commit/` is also in `docs/articles/oomkill-to-commit.md`
for dev.to. Change both. The questions under `#faq` are repeated in the JSON-LD
block at the top of `index.html`. Change both there too.

A new page needs a title, a description, a canonical URL, a line in
`sitemap.xml` and a link from `#guides`. Do not put release numbers of
downloads on it, because `bump-version.sh` only updates `index.html`.

## Deploy

`.github/workflows/pages.yml` publishes `site/` on every push to `main`. To
look at it locally:

```sh
python3 -m http.server -d site 8080   # then open http://localhost:8080
```
