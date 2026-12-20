import { create } from 'zustand';
import { persist } from 'zustand/middleware';

export type ChannelTab = 'manual' | 'site';

type ChannelTabState = {
    activeTab: ChannelTab;
    setActiveTab: (tab: ChannelTab) => void;
};

// useChannelTabStore 保存渠道页当前标签（Manual / Site），默认展示普通渠道。
export const useChannelTabStore = create<ChannelTabState>()(
    persist(
        (set) => ({
            activeTab: 'manual',
            setActiveTab: (tab) => set({ activeTab: tab }),
        }),
        {
            name: 'octopus:channel-tab',
            partialize: (state) => ({ activeTab: state.activeTab }),
            merge: (persistedState, currentState) => {
                const stored = (persistedState as { activeTab?: unknown } | undefined)?.activeTab;
                return {
                    ...currentState,
                    activeTab: stored === 'site' || stored === 'manual' ? stored : currentState.activeTab,
                };
            },
        },
    ),
);
