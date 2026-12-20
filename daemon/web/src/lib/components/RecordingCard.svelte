<script lang="ts">
    import type { Snippet } from 'svelte';

    let {
        colors,
        current = false,
        indicator,
        children,
    }: {
        colors: string;
        current?: boolean;
        indicator?: Snippet;
        children: Snippet;
    } = $props();
</script>

<div
    class="{colors} flex min-w-0 flex-1 flex-col gap-2 overflow-x-auto overflow-y-hidden rounded-md border p-4 drop-shadow"
>
    {#if current}
        <div class="flex items-start justify-between gap-2">
            <h2 class="mb-2 text-xl">Current Recording</h2>
            {@render indicator?.()}
        </div>
    {/if}
    {@render children()}
</div>
