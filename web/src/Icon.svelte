<script module lang="ts">
  const paths = {
    overview: "M3 4h7v7H3z M14 4h7v7h-7z M3 15h7v5H3z M14 15h7v5h-7z",
    "needs-you": "M3 13 6 5h12l3 8v6H3z M3 13h5l2 3h4l2-3h5",
    shaping: "m4 15 11-11a2 2 0 0 1 3 0l2 2a2 2 0 0 1 0 3L9 20l-6 1z M14 5l5 5 M4 15l5 5",
    queued: "M4 6h16M4 12h12M4 18h8",
    building: "M21 12a9 9 0 1 1-9-9v9z M16 3.9a9 9 0 0 1 4.1 4.1",
    done: "M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 1 1 19 0ZM8 12l3 3 5-6",
    later: "M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 1 1 19 0ZM12 7v5l3 2",
    down: "m6 9 6 6 6-6",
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
