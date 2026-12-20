import { useEffect } from 'react';
import { createPortal } from 'react-dom';
import { AnimatePresence, motion } from 'motion/react';
import { Button } from '@/components/ui/button';

interface ConfirmDialogProps {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    title: string;
    description: string;
    confirmLabel: string;
    cancelLabel: string;
    onConfirm: () => void;
    pending?: boolean;
    destructive?: boolean;
}

// ConfirmDialog 提供统一的确认弹窗: 使用 portal 渲染, 支持 Esc 关闭与危险操作样式。
export function ConfirmDialog({
    open,
    onOpenChange,
    title,
    description,
    confirmLabel,
    cancelLabel,
    onConfirm,
    pending = false,
    destructive = true,
}: ConfirmDialogProps) {
    useEffect(() => {
        if (!open) return;
        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape' && !pending) onOpenChange(false);
        };
        window.addEventListener('keydown', handleKeyDown);
        return () => window.removeEventListener('keydown', handleKeyDown);
    }, [open, pending, onOpenChange]);

    if (typeof document === 'undefined') return null;

    return createPortal(
        <AnimatePresence>
            {open ? (
                <>
                    <motion.div
                        key="confirm-backdrop"
                        initial={{ opacity: 0 }}
                        animate={{ opacity: 1 }}
                        exit={{ opacity: 0 }}
                        transition={{ duration: 0.15 }}
                        className="fixed inset-0 z-[70] bg-black/40 backdrop-blur-xs"
                        onClick={() => {
                            if (!pending) onOpenChange(false);
                        }}
                    />
                    <div className="fixed inset-0 z-[70] flex items-center justify-center p-4">
                        <motion.div
                            key="confirm-content"
                            role="dialog"
                            aria-modal="true"
                            aria-labelledby="confirm-dialog-title"
                            aria-describedby="confirm-dialog-description"
                            initial={{ opacity: 0, scale: 0.96, y: 8 }}
                            animate={{ opacity: 1, scale: 1, y: 0 }}
                            exit={{ opacity: 0, scale: 0.96, y: 8 }}
                            transition={{ duration: 0.18 }}
                            className="w-full max-w-md rounded-3xl border border-border bg-card p-6 text-card-foreground shadow-2xl"
                        >
                            <h3 id="confirm-dialog-title" className="text-base font-bold text-card-foreground">{title}</h3>
                            <p id="confirm-dialog-description" className="mt-2 text-sm leading-relaxed text-muted-foreground whitespace-pre-line">
                                {description}
                            </p>
                            <div className="mt-5 flex items-center justify-end gap-2">
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    className="rounded-xl"
                                    disabled={pending}
                                    onClick={() => onOpenChange(false)}
                                >
                                    {cancelLabel}
                                </Button>
                                <Button
                                    type="button"
                                    variant={destructive ? 'destructive' : 'default'}
                                    size="sm"
                                    className="rounded-xl"
                                    disabled={pending}
                                    onClick={onConfirm}
                                >
                                    {confirmLabel}
                                </Button>
                            </div>
                        </motion.div>
                    </div>
                </>
            ) : null}
        </AnimatePresence>,
        document.body,
    );
}
