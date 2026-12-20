import { useEffect, useId, useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import { cn } from '@/lib/utils';

type ModalProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    title: string;
    description?: string;
    closeLabel?: string;
    children: ReactNode;
    footer?: ReactNode;
    className?: string;
    bodyClassName?: string;
};

const FOCUSABLE_SELECTOR =
    'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

// Modal 提供本地可访问弹窗：Portal 渲染、Esc 关闭、背景滚动锁定、焦点循环与初始聚焦。
export function Modal({
    open,
    onOpenChange,
    title,
    description,
    closeLabel = 'Close',
    children,
    footer,
    className,
    bodyClassName,
}: ModalProps) {
    const titleId = useId();
    const descriptionId = useId();
    const panelRef = useRef<HTMLDivElement>(null);

    useEffect(() => {
        if (!open) return;

        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                const target = event.target as HTMLElement | null;
                if (
                    target?.closest(
                        '[data-slot="select-content"], [data-slot="popover-content"], [data-slot="tooltip-content"]',
                    )
                ) {
                    return;
                }
                event.preventDefault();
                onOpenChange(false);
                return;
            }
            if (event.key !== 'Tab') return;

            const panel = panelRef.current;
            if (!panel) return;
            const focusable = Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
                (element) => element.offsetParent !== null || element === document.activeElement,
            );
            if (focusable.length === 0) return;

            const first = focusable[0];
            const last = focusable[focusable.length - 1];
            const active = document.activeElement;
            const inside = active instanceof HTMLElement && active !== panel && panel.contains(active);
            if (event.shiftKey) {
                if (!inside || active === first) {
                    event.preventDefault();
                    last.focus();
                }
            } else if (!inside || active === last) {
                event.preventDefault();
                first.focus();
            }
        };

        const previousOverflow = document.body.style.overflow;
        document.body.style.overflow = 'hidden';
        document.addEventListener('keydown', handleKeyDown);

        const focusTimer = window.setTimeout(() => {
            const panel = panelRef.current;
            if (!panel) return;
            const target = panel.querySelector<HTMLElement>(
                'input:not([type="hidden"]):not([disabled]), textarea:not([disabled]), select:not([disabled])',
            );
            (target ?? panel).focus();
        }, 0);

        return () => {
            window.clearTimeout(focusTimer);
            document.body.style.overflow = previousOverflow;
            document.removeEventListener('keydown', handleKeyDown);
        };
    }, [open, onOpenChange]);

    if (!open) return null;

    return createPortal(
        <div className="fixed inset-0 z-50 flex items-center justify-center p-3 sm:p-4">
            <div
                aria-hidden="true"
                className="absolute inset-0 bg-black/45 backdrop-blur-xs"
                onClick={() => onOpenChange(false)}
            />
            <div
                ref={panelRef}
                role="dialog"
                aria-modal="true"
                aria-labelledby={titleId}
                aria-describedby={description ? descriptionId : undefined}
                tabIndex={-1}
                className={cn(
                    'relative z-10 flex max-h-[min(92dvh,54rem)] w-full max-w-xl flex-col overflow-hidden rounded-3xl border border-border bg-card text-card-foreground shadow-2xl outline-none',
                    className,
                )}
            >
                <header className="flex shrink-0 items-start justify-between gap-4 px-5 pt-5 pb-2 sm:px-6">
                    <div className="min-w-0 flex-1">
                        <h2 id={titleId} className="truncate text-xl font-bold text-card-foreground">
                            {title}
                        </h2>
                        {description ? (
                            <p id={descriptionId} className="mt-1 text-sm text-muted-foreground">
                                {description}
                            </p>
                        ) : null}
                    </div>
                    <button
                        type="button"
                        onClick={() => onOpenChange(false)}
                        aria-label={closeLabel}
                        className="shrink-0 rounded-lg p-1 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                    >
                        <X className="size-5" />
                    </button>
                </header>

                <div className={cn('min-h-0 flex-1 overflow-y-auto px-5 py-3 sm:px-6', bodyClassName)}>
                    {children}
                </div>

                {footer ? (
                    <footer className="flex shrink-0 flex-col-reverse gap-2 border-t border-border/60 px-5 py-4 sm:flex-row sm:justify-end sm:px-6">
                        {footer}
                    </footer>
                ) : null}
            </div>
        </div>,
        document.body,
    );
}
