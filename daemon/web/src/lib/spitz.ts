import type { SystemStats } from '$lib/systemStats';

export interface SpitzWindow {
    end_s: number;
    total: number;
    skipped: number;
    warnings: number;
    result: string;
}

interface SpitzStatus {
    state: string;
    uptime_s: number;
    since_s: number;
    bytes: number;
    history: SpitzWindow[];
    warning: SpitzWindow | null;
    system_stats: SystemStats | null;
    signal_dbm: number | null;
    controls: boolean;
}

const stateLabels = new Map([
    ['recording', 'Recording'],
    ['analysing', 'Analysing recording'],
    ['stopped', 'Recording stopped'],
    ['waiting-for-modem', 'Waiting for modem'],
    ['waiting-for-memory', 'Waiting for memory'],
    ['check-installation', 'Check installation'],
    ['needs-check', 'Recording halted'],
    ['recorder-unavailable', 'Recorder unavailable'],
    ['analyser-unavailable', 'Analyser unavailable'],
    ['unavailable', 'Recording status unavailable'],
]);

const resultLabels = new Map([
    ['checked', 'Analysis complete'],
    ['empty', 'No messages captured'],
    ['analysis-failed', 'Analysis failed'],
    ['discarded-low-memory', 'Skipped: low memory'],
]);

export const stateLabel = (state: string) => stateLabels.get(state) ?? 'Unknown recording status';
export const resultLabel = (result: string) =>
    resultLabels.get(result) ?? 'Unknown analysis result';

function isCount(value: unknown): value is number {
    return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
}

function isWindow(value: unknown): value is SpitzWindow {
    const item = value as Partial<SpitzWindow> | null;
    return (
        !!item &&
        isCount(item.end_s) &&
        isCount(item.total) &&
        isCount(item.skipped) &&
        isCount(item.warnings) &&
        typeof item.result === 'string'
    );
}

function hasSystemStats(stats: SystemStats | null | undefined): stats is SystemStats {
    return [
        stats?.runtime_metadata?.rayhunter_version,
        stats?.disk_stats?.used_percent,
        stats?.disk_stats?.used_size,
        stats?.disk_stats?.available_size,
        stats?.memory_stats?.free,
        stats?.memory_stats?.used,
    ].every((value) => typeof value === 'string');
}

export function parseSpitzStatus(value: unknown): SpitzStatus {
    const status = value as Partial<SpitzStatus> | null;
    if (
        !status ||
        typeof status.state !== 'string' ||
        !isCount(status.uptime_s) ||
        !isCount(status.since_s) ||
        !isCount(status.bytes) ||
        !Array.isArray(status.history) ||
        !status.history.every(isWindow) ||
        (status.warning !== null && !isWindow(status.warning))
    ) {
        throw new Error('The router returned an unreadable recording status.');
    }
    return {
        state: status.state,
        uptime_s: status.uptime_s,
        since_s: status.since_s,
        bytes: status.bytes,
        history: status.history,
        warning: status.warning,
        system_stats: hasSystemStats(status.system_stats) ? status.system_stats : null,
        signal_dbm: Number.isFinite(status.signal_dbm) ? status.signal_dbm! : null,
        controls: status.controls === true,
    };
}

export function readableBytes(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KiB`;
    return `${(bytes / 1024 ** 2).toFixed(1)} MiB`;
}

export function relativeTime(seconds: number): string {
    if (seconds < 5) return 'Just now';
    if (seconds < 60) return `${seconds}s ago`;
    if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
    return `${Math.floor(seconds / 3600)}h ago`;
}

export function summaryUrl({ end_s, total, skipped, warnings, result }: SpitzWindow): string {
    // Export only the aggregate fields, including a recognised analysis result.
    const summary = {
        end_s,
        total,
        skipped,
        warnings,
        result: resultLabels.has(result) ? result : 'unknown',
    };
    return `data:application/json;charset=utf-8,${encodeURIComponent(JSON.stringify(summary, null, 2))}`;
}
