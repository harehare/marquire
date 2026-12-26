// The landing page's Tailwind theme. `make site` writes docs/assets/site.css.
const path = require("node:path");

const c = (v) => `rgb(var(${v}) / <alpha-value>)`;

module.exports = {
  content: [path.join(__dirname, "../../docs/index.html")],
  theme: {
    extend: {
      colors: {
        base: c("--c-base"), surface: c("--c-surface"), raised: c("--c-raised"), line: c("--c-line"),
        ink: c("--c-ink"), "ink-dim": c("--c-ink-dim"), "ink-faint": c("--c-ink-faint"),
        accent: c("--c-accent"), "accent-hover": c("--c-accent-hover"),
      },
      fontFamily: {
        headline: ["Sora", "sans-serif"],
        body: ["Inter", "sans-serif"],
        mono: ["JetBrains Mono", "monospace"],
      },
    },
  },
};
