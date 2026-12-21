import { SettingProxyPool } from '@/components/modules/setting/ProxyPool';

// ProxyPage 是独立的「代理节点」顶层页面，承载 Clash 订阅管理、sing-box 单端口引擎控制与节点出口实测。
export function ProxyPage() {
    return (
        <div className="@container h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-4">
            <SettingProxyPool />
        </div>
    );
}
