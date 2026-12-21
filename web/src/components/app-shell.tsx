import type { CSSProperties, ReactNode } from 'react';
import { useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import { AnimatePresence, motion } from 'motion/react';
import { Moon, Sun } from 'lucide-react';
import { useTranslations } from 'use-intl';
import Logo from '@/components/modules/logo';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { useTheme } from '@/provider/theme';
import { NAV_ITEMS, useAppStore } from '@/stores/app';
import { preloadPage } from '@/lib/page-preload';
import { cn } from '@/lib/utils';

// AppShell 作为普通用户界面的稳定布局层，统一渲染导航、顶栏和页面内容。
export function AppShell({ children, actions }: { children: ReactNode; actions?: ReactNode }) {
    const currentPage = useAppStore((state) => state.currentPage);
    const direction = useAppStore((state) => state.direction);
    const setCurrentPage = useAppStore((state) => state.setCurrentPage);
    const { resolvedTheme, setTheme } = useTheme();
    const t = useTranslations('navbar');
    const tSetting = useTranslations('setting');
    const activeIndex = NAV_ITEMS.findIndex((route) => route.id === currentPage); // activeIndex 表示选中项在 Dock 中的位置。
    const [hoveredIndex, setHoveredIndex] = useState<number | null>(null); // hoveredIndex 表示当前悬浮项的位置。
    const [isNavHovered, setIsNavHovered] = useState(false); // isNavHovered 表示悬浮背景是否显示。
    const hoverIndicatorRef = useRef<HTMLSpanElement>(null); // hoverIndicatorRef 用于在淡入前确认悬浮背景的新位置。

    const toggleTheme = () => {
        setTheme(resolvedTheme === 'dark' ? 'light' : 'dark');
    };

    return (
        <div className="mx-auto flex h-dvh max-w-6xl animate-in flex-col overflow-hidden px-3 fade-in duration-300 md:grid md:grid-cols-[auto_1fr] md:grid-rows-[auto_minmax(0,1fr)] md:gap-x-6 md:px-6">
            <div className="relative z-50 md:row-span-2 md:min-h-screen">
                <nav
                    aria-label="Main Navigation"
                    className={cn(
                        'glass-dock fixed bottom-5 left-1/2 isolate -translate-x-1/2 flex animate-in items-center gap-1 p-2.5 fade-in zoom-in-95 duration-300',
                        'md:sticky md:top-28 md:left-auto md:bottom-auto md:translate-x-0 md:flex-col md:gap-2.5 md:p-3',
                        'bg-sidebar text-sidebar-foreground border border-sidebar-border rounded-[1.75rem]',
                    )}
                    onMouseLeave={() => setIsNavHovered(false)}
                >
                    <span
                        aria-hidden="true"
                        className="glow-primary pointer-events-none absolute left-2.5 top-2.5 z-10 size-8 rounded-xl bg-sidebar-primary transition-transform duration-300 ease-out [transform:translateX(var(--nav-offset-x))] md:left-3 md:top-3 md:size-12 md:rounded-2xl md:[transform:translateY(var(--nav-offset-y))]"
                        style={{
                            '--nav-offset-x': `${activeIndex * 2.25}rem`,
                            '--nav-offset-y': `${activeIndex * 3.625}rem`,
                        } as CSSProperties}
                    />
                    <span
                        ref={hoverIndicatorRef}
                        aria-hidden="true"
                        className={cn(
                            'pointer-events-none absolute left-2.5 top-2.5 z-0 size-8 [transform:translateX(var(--nav-offset-x))] md:left-3 md:top-3 md:size-12 md:[transform:translateY(var(--nav-offset-y))]',
                            isNavHovered ? 'transition-transform duration-300 ease-out' : 'transition-none',
                        )}
                        style={{
                            '--nav-offset-x': `${(hoveredIndex ?? activeIndex) * 2.25}rem`,
                            '--nav-offset-y': `${(hoveredIndex ?? activeIndex) * 3.625}rem`,
                        } as CSSProperties}
                    >
                        <span
                            className="absolute inset-0 rounded-xl bg-sidebar-accent transition-opacity duration-250 ease-out md:rounded-2xl"
                            style={{ opacity: isNavHovered ? 1 : 0 }}
                        />
                    </span>
                    {NAV_ITEMS.map((route, index) => {
                        const isActive = currentPage === route.id;
                        const label = t(route.id);

                        return (
                            <Tooltip key={route.id}>
                                <TooltipTrigger asChild>
                                    <button
                                        type="button"
                                        aria-label={label}
                                        aria-current={isActive ? 'page' : undefined}
                                        onMouseEnter={() => {
                                            // 首次进入先在不可见状态下定位，避免背景从上一次位置移动过来。
                                            if (isNavHovered) {
                                                setHoveredIndex(index);
                                            } else {
                                                flushSync(() => setHoveredIndex(index));
                                                hoverIndicatorRef.current?.getBoundingClientRect();
                                                setIsNavHovered(true);
                                            }
                                            preloadPage(route.id);
                                        }}
                                        onFocus={() => preloadPage(route.id)}
                                        onTouchStart={() => preloadPage(route.id)}
                                        onClick={() => {
                                            preloadPage(route.id);
                                            setCurrentPage(route.id);
                                        }}
                                        className={cn(
                                            'relative z-20 flex size-8 items-center justify-center rounded-xl p-1.5 transition-[color,transform] duration-150 ease-out hover:z-30 hover:scale-105 active:scale-95 md:size-12 md:rounded-2xl md:p-3',
                                            isActive
                                                ? 'text-sidebar-primary-foreground'
                                                : 'text-sidebar-foreground/65 hover:text-sidebar-foreground',
                                        )}
                                    >
                                        <span className="relative z-10">
                                            <route.icon strokeWidth={isActive ? 2.25 : 1.9} />
                                        </span>
                                    </button>
                                </TooltipTrigger>
                                <TooltipContent side="right" sideOffset={14} className="hidden md:block font-medium">
                                    {label}
                                </TooltipContent>
                            </Tooltip>
                        );
                    })}
                </nav>
            </div>

            <header className="my-3 flex flex-none items-center gap-x-3 px-1.5 md:my-5">
                <div className="relative flex size-11 shrink-0 items-center justify-center rounded-2xl border border-primary/20 bg-primary/10 shadow-[0_0_24px_-6px_var(--primary-glow)] md:size-12">
                    <Logo size={34} />
                </div>
                <div className="min-w-0 flex-1 overflow-hidden">
                    <AnimatePresence mode="wait" custom={direction}>
                        <motion.div
                            key={currentPage}
                            custom={direction}
                            variants={{
                                initial: (value: number) => ({ y: 24 * value, opacity: 0 }),
                                animate: { y: 0, opacity: 1 },
                                exit: (value: number) => ({ y: -24 * value, opacity: 0 }),
                            }}
                            initial="initial"
                            animate="animate"
                            exit="exit"
                            transition={{ duration: 0.24, ease: [0.22, 1, 0.36, 1] }}
                            className="flex items-center"
                        >
                            <span className="truncate text-2xl font-bold tracking-tight md:text-3xl">
                                {t(currentPage)}
                            </span>
                        </motion.div>
                    </AnimatePresence>
                </div>
                <div className="ml-auto flex items-center gap-1.5">
                    {actions}
                    <Tooltip>
                        <TooltipTrigger asChild>
                            <button
                                type="button"
                                onClick={toggleTheme}
                                aria-label={tSetting('theme.label')}
                                className="relative flex size-9 items-center justify-center rounded-xl border border-transparent text-muted-foreground transition-all hover:border-border/70 hover:bg-card/80 hover:text-foreground active:scale-95"
                            >
                                <Sun className="size-4 rotate-0 scale-100 transition-all duration-300 dark:-rotate-90 dark:scale-0" />
                                <Moon className="absolute size-4 rotate-90 scale-0 transition-all duration-300 dark:rotate-0 dark:scale-100" />
                            </button>
                        </TooltipTrigger>
                        <TooltipContent side="bottom" sideOffset={8}>
                            {resolvedTheme === 'dark' ? tSetting('theme.light') : tSetting('theme.dark')}
                        </TooltipContent>
                    </Tooltip>
                </div>
            </header>

            <main className="relative flex min-h-0 w-full min-w-0 flex-1 flex-col overflow-hidden">
                {children}
            </main>
        </div>
    );
}
