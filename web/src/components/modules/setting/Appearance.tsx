import { useTheme } from '@/provider/theme';
import { useTranslations } from 'use-intl';
import { Sun, Moon, Monitor, Languages } from 'lucide-react';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { useSettingStore, type Locale } from '@/stores/setting';
import { cn } from '@/lib/utils';

const THEME_OPTIONS = [
    { value: 'light', icon: Sun, key: 'theme.light' },
    { value: 'dark', icon: Moon, key: 'theme.dark' },
    { value: 'system', icon: Monitor, key: 'theme.system' },
] as const;

export function SettingAppearance() {
    const t = useTranslations('setting');
    const { theme, setTheme } = useTheme();
    const { locale, setLocale } = useSettingStore();

    return (
        <div className="rounded-3xl border border-border bg-card p-6 space-y-5">
            <h2 className="flex items-center gap-2.5 text-lg font-bold tracking-tight text-card-foreground">
                <span className="flex size-8 items-center justify-center rounded-xl bg-primary/12 text-primary ring-1 ring-primary/20">
                    <Sun className="size-4" />
                </span>
                {t('appearance')}
            </h2>

            {/* 主题：直观三段式玻璃态切换 */}
            <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex items-center gap-3">
                    {theme === 'dark' ? <Moon className="size-4.5 text-muted-foreground" /> : <Sun className="size-4.5 text-muted-foreground" />}
                    <span className="text-sm font-medium">{t('theme.label')}</span>
                </div>
                <div className="grid grid-cols-3 gap-1 rounded-xl border border-border/60 bg-muted/60 p-1 dark:bg-white/[0.04]">
                    {THEME_OPTIONS.map((option) => {
                        const Icon = option.icon;
                        const active = theme === option.value;
                        return (
                            <button
                                key={option.value}
                                type="button"
                                aria-pressed={active}
                                onClick={() => setTheme(option.value)}
                                className={cn(
                                    'inline-flex items-center justify-center gap-1.5 rounded-lg px-2.5 py-1.5 text-xs font-medium transition-all',
                                    active
                                        ? 'bg-primary text-primary-foreground shadow-[0_4px_12px_-4px_var(--primary-glow)]'
                                        : 'text-muted-foreground hover:text-foreground',
                                )}
                            >
                                <Icon className="size-3.5" />
                                <span>{t(option.key)}</span>
                            </button>
                        );
                    })}
                </div>
            </div>

            {/* 语言 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Languages className="size-4.5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('language.label')}</span>
                </div>
                <Select value={locale} onValueChange={(v) => setLocale(v as Locale)}>
                    <SelectTrigger className="w-36 rounded-xl">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent className="rounded-xl">
                        <SelectItem value="zh_hans" className="rounded-lg">{t('language.zh_hans')}</SelectItem>
                        <SelectItem value="zh_hant" className="rounded-lg">{t('language.zh_hant')}</SelectItem>
                        <SelectItem value="en" className="rounded-lg">{t('language.en')}</SelectItem>
                    </SelectContent>
                </Select>
            </div>
        </div>
    );
}
