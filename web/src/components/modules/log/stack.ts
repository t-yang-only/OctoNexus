import { isPendingStatus, type LogEntry } from '@/api/log';

// LogStackInfo 描述一叠相邻失败日志的折叠状态与汇总信息。
export interface LogStackInfo {
    ids: number[]; // 该叠全部成员在列表中的唯一 ID(从新到旧)。
    expanded: boolean;
    head: boolean;
    count: number;
    totalDurationNs: number;
    avgDurationNs: number;
}

export interface LogRow {
    log: LogEntry;
    stack?: LogStackInfo;
}

// isStackableFailure 判断日志是否可参与折叠: 仅终态 failed 可折叠, 进行中(running/committed)永不折叠。
function isStackableFailure(log: LogEntry): boolean {
    return !isPendingStatus(log.status) && log.status === 'failed';
}

/**
 * 把相邻、均失败且客户端模型与 API Key 名称相同的日志折成一叠。
 * 折叠时整叠只出一行(最新一条); 任一成员在 expanded 里就整叠展开,
 * 这样新失败并入或翻页并入更老的失败时, 展开状态不会丢。
 */
export function groupLogRows(logs: LogEntry[], expanded: ReadonlySet<number>): LogRow[] {
    const rows: LogRow[] = [];
    for (let i = 0; i < logs.length;) {
        const head = logs[i];
        let j = i + 1;
        if (isStackableFailure(head)) {
            while (
                j < logs.length
                && isStackableFailure(logs[j])
                && logs[j].model === head.model
                && (logs[j].api_key_name ?? '') === (head.api_key_name ?? '')
            ) {
                j += 1;
            }
        }
        if (j - i < 2) {
            rows.push({ log: head });
        } else {
            const run = logs.slice(i, j);
            const ids = run.map((log) => log.id);
            const totalDurationNs = run.reduce((sum, log) => sum + (Number.isFinite(log.duration) ? log.duration : 0), 0);
            const avgDurationNs = totalDurationNs / run.length;
            const stackExpanded = ids.some((id) => expanded.has(id));
            if (stackExpanded) {
                run.forEach((log, index) => {
                    rows.push({
                        log,
                        stack: {
                            ids,
                            expanded: true,
                            head: index === 0,
                            count: run.length,
                            totalDurationNs,
                            avgDurationNs,
                        },
                    });
                });
            } else {
                rows.push({
                    log: head,
                    stack: {
                        ids,
                        expanded: false,
                        head: true,
                        count: run.length,
                        totalDurationNs,
                        avgDurationNs,
                    },
                });
            }
        }
        i = j;
    }
    return rows;
}

/**
 * 列表行 key: 折叠叠层使用最老成员 ID, 新失败并入叠层时行身份保持不变,
 * 虚拟列表的已测高度与滚动位置不会被重置。
 */
export function logRowKey(row: LogRow): string {
    const stack = row.stack;
    const id = stack && !stack.expanded ? stack.ids[stack.ids.length - 1] : row.log.id;
    return `log-${id}`;
}
