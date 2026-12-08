import { test } from "node:test";
import assert from "node:assert/strict";
import { markdown } from "./markdown.ts";

const cases: { name: string; src: string; inline?: boolean; want: string }[] = [
  { name: "paragraphs", src: "one\n\ntwo", want: "<p>one</p><p>two</p>" },
  { name: "line break", src: "one\ntwo", want: "<p>one<br>two</p>" },
  { name: "crlf", src: "one\r\ntwo", want: "<p>one<br>two</p>" },
  { name: "headings", src: "# Top\n### Sub ###\ntext", want: "<h1>Top</h1><h3>Sub</h3><p>text</p>" },
  { name: "hash without space", src: "#1 thing", want: "<p>#1 thing</p>" },
  { name: "bullets", src: "- a\n* b\n+ c", want: "<ul><li>a</li><li>b</li><li>c</li></ul>" },
  { name: "numbered", src: "1. a\n2. b", want: "<ol><li>a</li><li>b</li></ol>" },
  { name: "numbered from 3", src: "3) a\n4) b", want: '<ol start="3"><li>a</li><li>b</li></ol>' },
  { name: "nested", src: "- a\n  - b\n- c", want: "<ul><li>a<ul><li>b</li></ul></li><li>c</li></ul>" },
  { name: "loose list", src: "- a\n\n- b", want: "<ul><li>a</li><li>b</li></ul>" },
  { name: "list then numbered", src: "- a\n1. b", want: "<ul><li>a</li></ul><ol><li>b</li></ol>" },
  { name: "list continuation", src: "- a\n  more", want: "<ul><li>a<br>more</li></ul>" },
  { name: "list then paragraph", src: "- a\n\nafter", want: "<ul><li>a</li></ul><p>after</p>" },
  { name: "paragraph then list", src: "before\n- a", want: "<p>before</p><ul><li>a</li></ul>" },
  {
    name: "tasks",
    src: "- [ ] todo\n- [x] done",
    want: '<ul><li class="task"><input type="checkbox" disabled> todo</li><li class="task"><input type="checkbox" disabled checked> done</li></ul>',
  },
  { name: "fence", src: "```go\nif a < b {\n  *x* `y`\n}\n```\nafter", want: "<pre><code>if a &lt; b {\n  *x* `y`\n}</code></pre><p>after</p>" },
  { name: "unclosed fence", src: "```\ncode", want: "<pre><code>code</code></pre>" },
  { name: "quote", src: "> said\n> more\nnext", want: "<blockquote>said<br>more</blockquote><p>next</p>" },
  { name: "inline code", src: "run `go test` now", want: "<p>run <code>go test</code> now</p>" },
  { name: "code keeps marks", src: "`**a** _b_ https://x.io`", want: "<p><code>**a** _b_ https://x.io</code></p>" },
  { name: "double backticks", src: "`` a`b ``", want: "<p><code>a`b</code></p>" },
  { name: "unclosed double backticks", src: "`` foo `bar`", want: "<p>`` foo <code>bar</code></p>" },
  { name: "backticks in code", src: "` `` `", want: "<p><code>``</code></p>" },
  { name: "code at line start", src: "```foo``` is code\n\nnext", want: "<p><code>foo</code> is code</p><p>next</p>" },
  {
    name: "code in link url",
    src: "[a](https://x.io/`foo`)",
    want: '<p>[a](<a href="https://x.io/" target="_blank" rel="noreferrer">https://x.io/</a><code>foo</code>)</p>',
  },
  { name: "inline fence", src: "See:\n```go\nx\n```", inline: true, want: "See:\n```go\nx\n```" },
  { name: "bold", src: "a **b c** d", want: "<p>a <strong>b c</strong> d</p>" },
  { name: "italic", src: "a *b* _c_ d", want: "<p>a <em>b</em> <em>c</em> d</p>" },
  { name: "snake case", src: "snake_case_name and 2 * 3 * 4", want: "<p>snake_case_name and 2 * 3 * 4</p>" },
  {
    name: "link",
    src: "see [the **docs**](https://x.io/a_b_c) now",
    want: '<p>see <a href="https://x.io/a_b_c" target="_blank" rel="noreferrer">the <strong>docs</strong></a> now</p>',
  },
  {
    name: "bare url",
    src: "at https://x.io/a?b=1&c=2.",
    want: '<p>at <a href="https://x.io/a?b=1&amp;c=2" target="_blank" rel="noreferrer">https://x.io/a?b=1&amp;c=2</a>.</p>',
  },
  {
    name: "bare url in angle brackets",
    src: "<http://x.io>",
    want: '<p>&lt;<a href="http://x.io" target="_blank" rel="noreferrer">http://x.io</a>&gt;</p>',
  },
  { name: "empty url", src: "https:// alone", want: "<p>https:// alone</p>" },
  { name: "javascript link", src: "[x](javascript:alert(1))", want: "<p>[x](javascript:alert(1))</p>" },
  { name: "relative link", src: "[x](/path)", want: "<p>[x](/path)</p>" },
  { name: "script", src: "<script>alert('x')</script>", want: "<p>&lt;script&gt;alert(&#39;x&#39;)&lt;/script&gt;</p>" },
  { name: "img onerror", src: '<img src=x onerror="alert(1)">', want: "<p>&lt;img src=x onerror=&quot;alert(1)&quot;&gt;</p>" },
  {
    name: "quote in url",
    src: 'https://x.io/"onmouseover="alert(1)',
    want: '<p><a href="https://x.io/" target="_blank" rel="noreferrer">https://x.io/</a>&quot;onmouseover=&quot;alert(1)</p>',
  },
  {
    name: "quote in link",
    src: '[x](https://x.io/"onclick="a)',
    want: '<p><a href="https://x.io/&quot;onclick=&quot;a" target="_blank" rel="noreferrer">x</a></p>',
  },
  { name: "html in code", src: "`<b>`", want: "<p><code>&lt;b&gt;</code></p>" },
  { name: "nul placeholder", src: "a\u00000\u0000b `c`", want: "<p>a0b <code>c</code></p>" },
  { name: "inline", src: "use `x` and **y**\n- not a list", inline: true, want: "use <code>x</code> and <strong>y</strong>\n- not a list" },
  { name: "inline escapes", src: "# <i>no</i>", inline: true, want: "# &lt;i&gt;no&lt;/i&gt;" },
  { name: "empty", src: "", want: "" },
];

for (const c of cases) {
  test(c.name, () => {
    assert.equal(markdown(c.src, c.inline), c.want);
  });
}
