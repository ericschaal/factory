<script module lang="ts">
  const paths = {
    usage: "M3 3v18h18M8 16v-5m5 5V5m5 11V8",
    overview: "M3 4h7v7H3z M14 4h7v7h-7z M3 15h7v5H3z M14 15h7v5h-7z",
    "needs-you": "M3 13 6 5h12l3 8v6H3z M3 13h5l2 3h4l2-3h5",
    shaping: "m4 15 11-11a2 2 0 0 1 3 0l2 2a2 2 0 0 1 0 3L9 20l-6 1z M14 5l5 5 M4 15l5 5",
    queued: "M4 6h16M4 12h12M4 18h8",
    dependencies: "M2 9h6v6H2zM16 3h6v6h-6zM16 15h6v6h-6zM8 12h4M16 6h-2a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2",
    list: "M8 6h13M8 12h13M8 18h13M3 6h.5M3 12h.5M3 18h.5",
    arrow: "M3 12h18m-6-6 6 6-6 6",
    merge: "M6 8a2.5 2.5 0 1 1 0-5 2.5 2.5 0 1 1 0 5Zm0 13a2.5 2.5 0 1 1 0-5 2.5 2.5 0 1 1 0 5Zm0-13v8 M18 21a2.5 2.5 0 1 1 0-5 2.5 2.5 0 1 1 0 5ZM6 8q0 4 6 4t6 4",
    external: "M10 5H5v14h14v-5M13 4h7v7m0-7L10 14",
    building: "M21 12a9 9 0 1 1-9-9v9z M16 3.9a9 9 0 0 1 4.1 4.1",
    done: "M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 1 1 19 0ZM8 12l3 3 5-6",
    later: "M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 1 1 19 0ZM12 7v5l3 2",
    down: "m6 9 6 6 6-6",
    right: "m9 6 6 6-6 6",
    repo: "M5 18V5a2 2 0 0 1 2-2h12v18H7a2.5 2.5 0 0 1 0-5h12 M9 7h6",
    pr: "M6 8a2.5 2.5 0 1 1 0-5 2.5 2.5 0 1 1 0 5Zm0 13a2.5 2.5 0 1 1 0-5 2.5 2.5 0 1 1 0 5Zm0-13v8 M18 21a2.5 2.5 0 1 1 0-5 2.5 2.5 0 1 1 0 5Zm0-5V9a3 3 0 0 0-3-3h-3m3-3-3 3 3 3",
    alarm: "M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 1 1 19 0ZM12 7v6m0 3v.1",
    ask: "M3 17V6a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H9l-6 3z M9 9a3 3 0 1 1 5 2l-2 1m0 3v.1",
    act: "m12 2 8 3v6q0 7-8 11-8-4-8-11V5z M8.5 11.5l2.5 2.5 4.5-5",
    repeat: "M4 10a8 8 0 1 1 1.5 7M4 4v6h6",
    link: "m10 14 4-4 M7 12l-2 2a4 4 0 0 0 5 6l4-4 M17 12l2-2a4 4 0 0 0-5-6l-4 4",
    send: "m21 3-7 18-3-8-8-3z M11 13 21 3",
    check: "m4 12 5 5L20 6",
    copy: "M9 9h12v12H9z M5 15H3V3h12v2",
    trash: "M3 6h18M9 6V3h6v3m-9 0 1 15h10l1-15M10 10v7m4-7v7",
    search: "M18 10.5a7.5 7.5 0 1 1-15 0 7.5 7.5 0 0 1 15 0ZM16 16l5 5",
    close: "m6 6 12 12M6 18 18 6",
  };
</script>

<script lang="ts">
  let { name, size = 16 }: { name: keyof typeof paths; size?: number } = $props();
</script>

<svg aria-hidden="true" width={size} height={size} viewBox="0 0 24 24" fill="none"
  stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round">
  <path d={paths[name]} />
</svg>
