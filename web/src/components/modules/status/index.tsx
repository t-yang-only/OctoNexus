import { ChannelStatusPanel } from '@/components/modules/monitor/ChannelStatusPanel';

// ChannelStatusPage 是独立的「渠道监控」顶层页面，与「监控」页完全分离。
export function ChannelStatusPage() {
    return (
        <div className="@container h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-4">
            <ChannelStatusPanel />
        </div>
    );
}
