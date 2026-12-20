<script lang="ts">
    import { onMount } from 'svelte';
    import RecordingCard from './RecordingCard.svelte';
    import SystemStatsTable from './SystemStatsTable.svelte';
    import WarningIcon from './WarningIcon.svelte';
    import {
        parseSpitzStatus,
        readableBytes,
        relativeTime,
        resultLabel,
        stateLabel,
        summaryUrl,
    } from '$lib/spitz';

    const stoppable = new Set([
        'recording',
        'analysing',
        'waiting-for-modem',
        'waiting-for-memory',
        'recorder-unavailable',
        'analyser-unavailable',
    ]);
    function actionForState(state: string | undefined) {
        if (state === 'stopped') return 'start';
        return state && stoppable.has(state) ? 'stop' : null;
    }

    const windowSeconds = 60;
    const pollDelay = 4000;
    const pollTimeout = 3500;
    const staleAfter = 12;
    let status = $state<ReturnType<typeof parseSpitzStatus>>();
    let receivedAt = $state(0);
    let now = $state(0);
    let connectionError = $state('');
    let warningsOnly = $state(false);
    let ownerCode = $state('');
    let controlForm = $state(false);
    let sending = $state(false);
    let controlMessage = $state('');
    let controlFailed = $state(false);
    let queueRefresh = (_delay: number) => {};

    const updateAge = $derived(Math.max(0, Math.floor((now - receivedAt) / 1000)));
    const stale = $derived(!!status && (!!connectionError || updateAge >= staleAfter));
    const recording = $derived(status?.state === 'recording');
    const analysing = $derived(status?.state === 'analysing');
    const stateElapsed = $derived(
        status ? Math.max(0, status.uptime_s - status.since_s + (stale ? 0 : updateAge)) : 0
    );
    const elapsed = $derived(Math.min(stateElapsed, windowSeconds));
    const delayed = $derived(
        !stale && ((recording && stateElapsed > 75) || (analysing && stateElapsed > 120))
    );
    const controlAction = $derived(actionForState(status?.state));
    const controlLabel = $derived(controlAction === 'stop' ? 'Stop recording' : 'Start recording');
    const latest = $derived(status?.history[0]);
    const history = $derived.by(() => {
        if (!status) return [];
        const { history, warning } = status;
        const windows =
            warning && !history.some((entry) => entry.end_s === warning.end_s)
                ? [...history, warning].sort((a, b) => b.end_s - a.end_s)
                : history;
        return warningsOnly ? windows.filter((item) => item.warnings > 0) : windows;
    });

    onMount(() => {
        let timer: ReturnType<typeof setTimeout>;
        let active: AbortController | undefined;
        let disposed = false;

        queueRefresh = (delay) => {
            clearTimeout(timer);
            if (!disposed && !document.hidden && !active) {
                timer = setTimeout(refresh, delay);
            }
        };

        async function refresh() {
            if (disposed || document.hidden || active) return;
            active = new AbortController();
            const timeout = setTimeout(() => active?.abort(), pollTimeout);
            try {
                const response = await fetch('/api/spitz', {
                    cache: 'no-store',
                    redirect: 'error',
                    signal: active.signal,
                });
                if (!response.ok)
                    throw new Error(`Router status unavailable (HTTP ${response.status}).`);
                const payload: unknown = await response.json().catch(() => {
                    throw new Error('The router returned an unreadable recording status.');
                });
                const next = parseSpitzStatus(payload);
                if (!next.controls || controlAction !== actionForState(next.state)) {
                    ownerCode = '';
                    controlForm = false;
                }
                status = next;
                now = receivedAt = performance.now();
                connectionError = '';
            } catch (error) {
                if (!disposed && !document.hidden) {
                    connectionError = active.signal.aborted
                        ? 'The router did not answer in time.'
                        : error instanceof TypeError
                          ? 'Could not reach the router.'
                          : error instanceof Error
                            ? error.message
                            : 'Router status unavailable.';
                    ownerCode = '';
                    controlForm = false;
                }
            } finally {
                clearTimeout(timeout);
                active = undefined;
                queueRefresh(pollDelay);
            }
        }

        function visibilityChanged() {
            if (document.hidden) {
                clearTimeout(timer);
                ownerCode = '';
                controlForm = false;
            } else {
                now = performance.now();
                queueRefresh(0);
            }
        }

        void refresh();
        const clock = setInterval(() => {
            if (!document.hidden) now = performance.now();
        }, 1000);
        document.addEventListener('visibilitychange', visibilityChanged);
        return () => {
            disposed = true;
            active?.abort();
            clearTimeout(timer);
            clearInterval(clock);
            document.removeEventListener('visibilitychange', visibilityChanged);
        };
    });

    async function submitControl(event: SubmitEvent) {
        event.preventDefault();
        const code = ownerCode.trim();
        const action = controlAction;
        if (!/^[a-z0-9]{16}$/.test(code) || !action || !status?.controls || stale || sending)
            return;
        sending = true;
        ownerCode = '';
        controlMessage = '';
        controlFailed = false;
        try {
            const response = await fetch(`/api/${action}-recording`, {
                method: 'POST',
                headers: { Authorization: `Bearer ${code}` },
                redirect: 'error',
                signal: AbortSignal.timeout(6000),
            });
            if (response.status !== 202) {
                throw new Error(
                    response.status === 401 || response.status === 403
                        ? 'The router refused the owner code or request.'
                        : `The router refused the request (HTTP ${response.status}).`
                );
            }
            controlForm = false;
            controlMessage = action === 'start' ? 'Start requested.' : 'Stop requested.';
        } catch (error) {
            controlFailed = true;
            controlMessage =
                error instanceof TypeError ||
                (error instanceof DOMException && error.name === 'TimeoutError')
                    ? 'Could not confirm the request. Check the recording status.'
                    : error instanceof Error
                      ? error.message
                      : 'Could not confirm the request. Check the recording status.';
        } finally {
            sending = false;
            queueRefresh(0);
        }
    }
</script>

<svelte:head><title>Rayhunter</title></svelte:head>

<main class="mx-auto flex w-full max-w-5xl flex-col gap-5 p-4 sm:px-6 sm:py-5">
    {#if !status}
        <div class="flex flex-col items-center gap-3 py-12 text-center" role="status">
            <img
                src="/rayhunter_orca_only.png"
                alt=""
                class="h-24 {connectionError ? '' : 'motion-safe:animate-spin'}"
            />
            {#if connectionError}
                <p class="text-xl font-semibold text-red-800">Rayhunter status unavailable</p>
                <p class="text-sm text-gray-700">{connectionError} Retrying automatically.</p>
            {:else}
                <p class="text-lg">Connecting to Rayhunter…</p>
            {/if}
        </div>
    {:else}
        {#if stale}
            <div
                class="flex items-start gap-2 rounded-md border border-red-200 bg-red-100 p-3 text-red-900"
                role="status"
            >
                <WarningIcon class="h-6 w-6 shrink-0" />
                <div>
                    <p class="font-semibold">Showing last received status</p>
                    <p class="text-sm">{connectionError || 'No recent update from the router.'}</p>
                </div>
            </div>
        {/if}

        <div class="grid gap-4 md:grid-cols-2">
            <RecordingCard
                current
                colors={stale
                    ? 'border-gray-200 bg-gray-100'
                    : delayed
                      ? 'border-amber-200 bg-amber-50'
                      : recording || analysing
                        ? 'border-green-100 bg-green-100'
                        : 'border-red-100 bg-red-100'}
            >
                {#snippet indicator()}
                    <img
                        src="/rayhunter_orca_only.png"
                        alt=""
                        class="h-9 w-9 shrink-0 object-contain"
                    />
                {/snippet}
                <p class="font-semibold" aria-live="polite">{stateLabel(status.state)}</p>

                {#if recording || analysing}
                    <div class="mt-3">
                        <div class="mb-1 flex justify-between gap-2 text-sm tabular-nums">
                            <span>
                                {recording
                                    ? `${elapsed} / ${windowSeconds} s`
                                    : 'One-minute recording'}
                            </span>
                            {#if recording}<span>{readableBytes(status.bytes)}</span>{/if}
                        </div>
                        {#if recording}
                            <progress
                                class="block h-2 w-full overflow-hidden rounded-full accent-rayhunter-blue"
                                aria-label="Current recording progress"
                                value={elapsed}
                                max={windowSeconds}
                            ></progress>
                        {/if}
                    </div>
                {/if}

                {#if delayed}
                    <p class="mt-2 text-sm font-medium text-amber-950">
                        This window is taking longer than expected.
                    </p>
                {/if}

                <div class="mt-4 border-t border-gray-400/30 pt-3 text-sm">
                    <span class="font-semibold">Last analysis</span>
                    {#if latest}
                        <p class="mt-1">
                            {resultLabel(latest.result)} · {relativeTime(
                                status.uptime_s - latest.end_s + (stale ? 0 : updateAge)
                            )}
                        </p>
                        {#if latest.result === 'checked' || latest.total > 0 || latest.skipped > 0}
                            <p class="mt-0.5">
                                {#if latest.result === 'checked'}
                                    <span
                                        class={latest.warnings ? 'font-semibold text-red-800' : ''}
                                    >
                                        {latest.warnings}
                                        {latest.warnings === 1 ? 'warning' : 'warnings'}
                                    </span>
                                {/if}
                                {#if latest.total > 0 || latest.skipped > 0}
                                    {#if latest.result === 'checked'}
                                        ·
                                    {/if}
                                    {latest.total}
                                    {latest.total === 1 ? 'message' : 'messages'}
                                    ({latest.skipped} skipped)
                                {/if}
                            </p>
                        {/if}
                    {:else}
                        <p class="mt-1">Waiting for the first completed window.</p>
                    {/if}
                </div>

                {#if status.warning}
                    <div
                        class="mt-2 flex items-start gap-2 rounded-md border border-red-200 bg-red-100 p-2.5 text-sm text-red-900"
                    >
                        <WarningIcon class="h-5 w-5 shrink-0" />
                        <div>
                            <p class="font-semibold">Latest warning</p>
                            <p>
                                {status.warning.warnings}
                                {status.warning.warnings === 1 ? 'warning' : 'warnings'} ·
                                {relativeTime(
                                    status.uptime_s - status.warning.end_s + (stale ? 0 : updateAge)
                                )}
                            </p>
                        </div>
                    </div>
                {/if}

                {#if status.controls && controlAction && !stale}
                    {#if controlForm}
                        <form class="mt-4 grid gap-2" onsubmit={submitControl} autocomplete="off">
                            <label class="text-sm font-semibold" for="spitz-owner-code"
                                >Owner code</label
                            >
                            <input
                                id="spitz-owner-code"
                                bind:value={ownerCode}
                                type="password"
                                autocomplete="off"
                                autocapitalize="none"
                                spellcheck={false}
                                minlength="16"
                                maxlength="16"
                                pattern={'[a-z0-9]{16}'}
                                required
                                placeholder="Enter owner code"
                                class="min-h-11 min-w-0 rounded border border-gray-400 bg-white px-3 text-base"
                            />
                            <div class="flex flex-wrap gap-2">
                                <button
                                    type="submit"
                                    disabled={!ownerCode.trim() || sending}
                                    class="min-h-11 rounded bg-rayhunter-dark-blue px-3 py-2 text-sm font-semibold text-white disabled:opacity-60"
                                    >{sending ? 'Sending…' : controlLabel}</button
                                >
                                <button
                                    type="button"
                                    disabled={sending}
                                    onclick={() => {
                                        ownerCode = '';
                                        controlForm = false;
                                    }}
                                    class="min-h-11 rounded px-3 py-2 text-sm font-medium text-gray-800"
                                    >Cancel</button
                                >
                            </div>
                        </form>
                    {:else}
                        <button
                            type="button"
                            disabled={sending}
                            onclick={() => {
                                controlMessage = '';
                                controlForm = true;
                            }}
                            class="mt-4 min-h-11 rounded bg-rayhunter-dark-blue px-3 py-2 text-sm font-semibold text-white disabled:opacity-60"
                            >{controlLabel}</button
                        >
                    {/if}
                {/if}
                {#if controlMessage}
                    <p
                        role="status"
                        class="mt-2 text-sm {controlFailed
                            ? 'font-medium text-red-900'
                            : 'text-gray-800'}"
                    >
                        {controlMessage}
                    </p>
                {/if}
            </RecordingCard>

            <section class="flex min-w-0 flex-col gap-2" aria-label="System information and signal">
                {#if status.system_stats}
                    <SystemStatsTable stats={status.system_stats} show_battery={false} />
                {:else}
                    <div class="rounded-md border border-gray-100 bg-gray-100 p-4 drop-shadow">
                        <h2 class="text-xl">System Information</h2>
                        <p class="mt-2 text-sm text-gray-700">System information unavailable.</p>
                    </div>
                {/if}
                {#if status.signal_dbm !== null}
                    <p class="rounded-md bg-gray-100 px-4 py-2 text-sm">
                        <strong>Signal (RSSI)</strong> · {status.signal_dbm} dBm
                    </p>
                {/if}
            </section>
        </div>

        <section aria-labelledby="spitz-history" class="min-w-0">
            <div class="mb-2 flex flex-wrap items-center justify-between gap-x-4">
                <h2 id="spitz-history" class="text-xl">History</h2>
                <label class="flex min-h-11 cursor-pointer items-center gap-2 text-sm font-medium">
                    <input
                        type="checkbox"
                        bind:checked={warningsOnly}
                        class="h-4 w-4 accent-rayhunter-blue"
                    />
                    Filter for Warnings
                </label>
            </div>
            {#if history.length}
                <ul class="flex flex-col gap-2">
                    {#each history as item (item.end_s)}
                        <li>
                            <details
                                class="rounded-md border {item.warnings
                                    ? 'border-red-200 bg-red-100'
                                    : 'border-gray-200 bg-gray-100'}"
                            >
                                <summary class="cursor-pointer px-3 py-3">
                                    <span class="font-semibold">{resultLabel(item.result)}</span>
                                    <span class="ml-1 text-xs text-gray-700">
                                        {relativeTime(
                                            status.uptime_s - item.end_s + (stale ? 0 : updateAge)
                                        )}
                                    </span>
                                    {#if item.result === 'checked' || item.warnings}
                                        <span
                                            class="mt-0.5 block pl-4 text-sm {item.warnings
                                                ? 'font-semibold text-red-800'
                                                : 'text-gray-700'}"
                                        >
                                            {item.warnings}
                                            {item.warnings === 1 ? 'warning' : 'warnings'}
                                        </span>
                                    {/if}
                                </summary>
                                <div class="border-t border-gray-400/30 px-3 py-2 text-sm">
                                    {#if item.result === 'checked'}
                                        <p>{item.total} messages · {item.skipped} skipped</p>
                                    {/if}
                                    <a
                                        class="inline-flex min-h-11 items-center font-medium text-rayhunter-dark-blue underline"
                                        download={`rayhunter-window-${item.end_s}.json`}
                                        href={summaryUrl(item)}>Download summary (JSON)</a
                                    >
                                </div>
                            </details>
                        </li>
                    {/each}
                </ul>
            {:else}
                <p class="rounded-md bg-gray-100 p-3 text-sm text-gray-700">
                    {warningsOnly
                        ? 'No warnings in the retained history.'
                        : 'No completed windows yet.'}
                </p>
            {/if}
        </section>
    {/if}
</main>
