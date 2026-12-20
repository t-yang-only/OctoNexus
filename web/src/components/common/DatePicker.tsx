import { useMemo, useState } from 'react';
import { CalendarDays } from 'lucide-react';
import { enUS, zhCN, zhTW } from 'date-fns/locale';
import { useLocale } from 'use-intl';
import { Calendar } from '@/components/ui/calendar';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';

// parseDate 把 yyyy-MM-dd 解析为本地日期, 非法值返回 undefined。
function parseDate(value: string): Date | undefined {
    const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
    if (!match) return undefined;
    const date = new Date(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
    if (Number.isNaN(date.getTime())) return undefined;
    return date;
}

// formatDate 把本地日期格式化为筛选参数使用的 yyyy-MM-dd。
function formatDate(date: Date): string {
    return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`;
}

interface DatePickerProps {
    value: string;
    onChange: (value: string) => void;
    placeholder: string;
    align?: 'start' | 'center' | 'end';
    className?: string;
}

// DatePicker 是项目内统一的日期选择器: 触发器沿用筛选栏的描边与圆角, 弹层使用自定义日历。
export function DatePicker({ value, onChange, placeholder, align = 'start', className }: DatePickerProps) {
    const locale = useLocale();
    const calendarLocale = locale.startsWith('zh-Hant') ? zhTW : locale.startsWith('zh') ? zhCN : enUS;
    const [open, setOpen] = useState(false);
    const selected = useMemo(() => parseDate(value), [value]);
    const [month, setMonth] = useState<Date>(() => selected ?? new Date());

    // 每次打开时把视图定位到已选日期或当前月, 避免 effect 内 setState 触发级联渲染。
    const handleOpenChange = (next: boolean) => {
        setOpen(next);
        if (next) setMonth(selected ?? new Date());
    };

    return (
        <Popover open={open} onOpenChange={handleOpenChange}>
            <PopoverTrigger asChild>
                <button
                    type="button"
                    className={cn(
                        'flex h-8 items-center gap-1.5 rounded-xl border border-border/70 bg-muted/20 px-2.5 text-xs transition-colors hover:bg-muted/40',
                        value ? 'text-foreground' : 'text-muted-foreground',
                        className
                    )}
                >
                    <CalendarDays aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
                    <span className="tabular-nums">{value || placeholder}</span>
                </button>
            </PopoverTrigger>
            <PopoverContent
                align={align}
                sideOffset={6}
                className="w-auto overflow-hidden rounded-2xl border border-border/60 bg-card p-0 shadow-xl"
            >
                <Calendar
                    mode="single"
                    locale={calendarLocale}
                    selected={selected}
                    month={month}
                    onMonthChange={setMonth}
                    onSelect={(date) => {
                        if (!date) return;
                        onChange(formatDate(date));
                        setOpen(false);
                    }}
                    classNames={{ today: '' }}
                />
            </PopoverContent>
        </Popover>
    );
}
