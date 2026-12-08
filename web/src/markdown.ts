// Markdown in bead and question text, which agents write, turned into HTML
// for {@html}. The input is escaped first and only the tags below are
// emitted, so no HTML in the text gets through.

const entities: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };

// Block markdown by default; inline only marks code, bold, italic and links
// and leaves line breaks to the page.
export function markdown(src: string, inline = false): string {
  const text = src.replace(/\r\n?/g, "\n").replace(/\0/g, "").replace(/[&<>"']/g, (c) => entities[c]);
  return inline ? spans(text) : blocks(text);
}

const link = (href: string, text: string) => `<a href="${href}" target="_blank" rel="noreferrer">${text}</a>`;
const emphasis = (s: string) =>
  s
    .replace(/\*\*(?=\S)(.+?)(?<=\S)\*\*/g, "<strong>$1</strong>")
    .replace(/(?<![\w*])\*(?=[^\s*])(.+?)(?<=[^\s*])\*(?![\w*])/g, "<em>$1</em>")
    .replace(/(?<!\w)_(?=\S)(.+?)(?<=\S)_(?!\w)/g, "<em>$1</em>");

// Code spans and links are set aside as \0n\0 while the other rules run, so
// those rules leave their insides alone.
function spans(text: string): string {
  const kept: string[] = [];
  const keep = (html: string) => `\0${kept.push(html) - 1}\0`;
  let s = text.replace(/(?<!`)(`+)(?!`)(.+?)(?<!`)\1(?!`)/g, (_, _ticks, code: string) => keep(`<code>${code.replace(/^ (.+) $/, "$1")}</code>`));
  s = s.replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)\0]+)\)/g, (_, t: string, href: string) => keep(link(href, emphasis(t))));
  s = s.replace(/https?:\/\/(?:(?!&lt;|&gt;|&quot;|&#39;)[^\s\0])+/g, (url: string) => {
    const end = url.match(/[.,;:!?)*_]*$/)![0];
    const href = url.slice(0, url.length - end.length);
    return href.length > href.indexOf("//") + 2 ? keep(link(href, href)) + end : url;
  });
  const restore = (x: string): string => x.replace(/\0(\d+)\0/g, (_, i: string) => restore(kept[+i]));
  return restore(emphasis(s));
}

const fence = /^( *)(`{3,}(?=[^`]*$)|~{3,})/;
const heading = /^ {0,3}(#{1,6})\s+(.*?)(?:\s+#+)?\s*$/;
const item = /^( *)([-*+]|(\d+)[.)])\s+(.*)$/;
const quote = /^ {0,3}&gt; ?(.*)$/;

function blocks(text: string): string {
  const out: string[] = [];
  let para: string[] = [];
  let quoted: string[] = [];
  // The open lists, outermost first, each with an item open.
  const lists: { indent: number; tag: "ul" | "ol" }[] = [];

  const endPara = () => {
    if (para.length) out.push(`<p>${para.map(spans).join("<br>")}</p>`);
    if (quoted.length) out.push(`<blockquote>${quoted.map(spans).join("<br>")}</blockquote>`);
    para = [];
    quoted = [];
  };
  const endLists = (indent = -1) => {
    while (lists.length && lists[lists.length - 1].indent > indent) out.push(`</li></${lists.pop()!.tag}>`);
  };

  const lines = text.split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    let m: RegExpMatchArray | null;
    if ((m = line.match(fence))) {
      endPara();
      if (!m[1]) endLists();
      const [indent, mark] = [m[1].length, m[2]];
      const code: string[] = [];
      while (++i < lines.length && !(lines[i].trim().startsWith(mark) && /^[`~]+$/.test(lines[i].trim()))) {
        code.push(lines[i].replace(new RegExp(`^ {0,${indent}}`), ""));
      }
      out.push(`<pre><code>${code.join("\n")}</code></pre>`);
    } else if (!line.trim()) {
      endPara();
    } else if ((m = line.match(item))) {
      endPara();
      const indent = m[1].length;
      const tag = m[3] ? "ol" : "ul";
      endLists(indent);
      const top = lists[lists.length - 1];
      if (top && top.indent === indent && top.tag !== tag) endLists(indent - 1);
      const same = lists[lists.length - 1];
      if (same && same.indent === indent) {
        out.push("</li><li");
      } else {
        lists.push({ indent, tag });
        const start = m[3] && +m[3] !== 1 ? ` start="${+m[3]}"` : "";
        out.push(`<${tag}${start}><li`);
      }
      const task = m[4].match(/^\[([ xX])\]\s+(.*)$/);
      out.push(
        task
          ? ` class="task"><input type="checkbox" disabled${task[1] === " " ? "" : " checked"}> ${spans(task[2])}`
          : `>${spans(m[4])}`,
      );
    } else if (lists.length && /^\s/.test(line)) {
      out.push(`<br>${spans(line.trim())}`);
    } else if ((m = line.match(heading))) {
      endPara();
      endLists();
      const n = m[1].length;
      out.push(`<h${n}>${spans(m[2])}</h${n}>`);
    } else if ((m = line.match(quote))) {
      if (para.length) endPara();
      endLists();
      quoted.push(m[1]);
    } else {
      if (quoted.length) endPara();
      endLists();
      para.push(line.trim());
    }
  }
  endPara();
  endLists();
  return out.join("");
}
