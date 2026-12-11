<script>
  export let rows = [];
</script>

{#each rows as row}
  <div class="row"><span>{row.title}</span><span>{row.status}</span></div>
{/each}

<style>
  .row {
    display: flex;
    gap: 8px;
    gap: 8px;
  }
</style>
