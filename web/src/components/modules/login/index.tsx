import { useState } from "react"
import { createPortal } from "react-dom"
import { useTranslations } from 'use-intl'
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { useLogin } from "@/api/user"
import { useAPIKeyLogin } from "@/api/apikey"
import { useTheme } from "@/provider/theme"
import Logo from "@/components/modules/logo"
import { ApiDocsContent } from "@/components/modules/docs"
import { AlertCircle, BookOpen, KeyRound, Moon, Sun, User, X } from "lucide-react"
import {
  Tabs,
  TabsList,
  TabsTrigger,
  TabsContent,
} from "@/components/ui/tabs"

type LoginMode = 'user' | 'apikey';

// LoginForm 渲染用户密码和 API Key 两种登录表单。
export function LoginForm() {
  const t = useTranslations('login')
  const tDocs = useTranslations('docs')
  const { resolvedTheme, setTheme } = useTheme()
  const [mode, setMode] = useState<LoginMode>('user')
  const [docsOpen, setDocsOpen] = useState(false)
  const [username, setUsername] = useState("")
  const [password, setPassword] = useState("")
  const [trustDevice, setTrustDevice] = useState(false) // trustDevice 表示是否请求后端签发 30 天登录凭证。
  const [apiKey, setApiKey] = useState("")
  const [error, setError] = useState<string | null>(null)

  const loginMutation = useLogin()
  const apiKeyLoginMutation = useAPIKeyLogin()

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setError(null)

    try {
      if (mode === 'user') {
        await loginMutation.mutateAsync({
          username,
          password,
          expire: trustDevice ? -1 : 86400,
        })
      } else {
        await apiKeyLoginMutation.mutateAsync(apiKey)
      }
    } catch (err: unknown) {
      const errorMessage = err instanceof Error ? err.message : t('error.generic')
      setError(errorMessage)
    }
  }

  const isPending = loginMutation.isPending || apiKeyLoginMutation.isPending

  const handleModeChange = (value: string) => {
    setMode(value as LoginMode)
    setError(null)
  }

  return (
    <div className="relative flex min-h-screen animate-in items-center justify-center overflow-hidden px-4 py-10 text-foreground fade-in duration-300">
      <div className="fixed top-5 right-5 z-20 flex items-center gap-2">
        <button
          type="button"
          onClick={() => setDocsOpen(true)}
          className="inline-flex h-10 items-center gap-1.5 rounded-2xl border border-border/80 bg-card/80 px-3.5 text-xs font-medium text-muted-foreground shadow-sm backdrop-blur-xl transition-all hover:border-primary/40 hover:text-foreground active:scale-95"
        >
          <BookOpen className="size-4 text-primary" />
          <span>{tDocs('navTitle')}</span>
        </button>
        <button
          type="button"
          onClick={() => setTheme(resolvedTheme === 'dark' ? 'light' : 'dark')}
          aria-label="Toggle theme"
          className="flex size-10 items-center justify-center rounded-2xl border border-border/80 bg-card/80 text-muted-foreground shadow-sm backdrop-blur-xl transition-all hover:border-primary/40 hover:text-foreground active:scale-95"
        >
          <Sun className="size-4 rotate-0 scale-100 transition-all duration-300 dark:-rotate-90 dark:scale-0" />
          <Moon className="absolute size-4 rotate-90 scale-0 transition-all duration-300 dark:rotate-0 dark:scale-100" />
        </button>
      </div>

      <div className="relative w-full max-w-[400px]">
        {/* Ambient halo behind login card */}
        <div
          aria-hidden="true"
          className="pointer-events-none absolute -inset-6 -z-10 rounded-[2.5rem] bg-[radial-gradient(circle_at_50%_0%,oklch(0.74_0.16_162/0.22),transparent_68%)] blur-2xl"
        />

        <div className="relative overflow-hidden rounded-3xl border border-border/80 bg-card p-7 sm:p-8">
          <div
            aria-hidden="true"
            className="pointer-events-none absolute inset-x-10 top-0 h-px bg-gradient-to-r from-transparent via-primary/50 to-transparent"
          />

          <header className="mb-7 flex flex-col items-center gap-3 text-center">
            <div className="flex size-16 items-center justify-center rounded-2xl border border-primary/25 bg-primary/10 shadow-[0_0_32px_-6px_var(--primary-glow)]">
              <Logo size={42} />
            </div>
            <h1 className="text-2xl font-bold tracking-tight">Octopus</h1>
          </header>

          <Tabs value={mode} onValueChange={handleModeChange}>
            <TabsList className="grid h-11 w-full grid-cols-2 rounded-2xl p-1">
              <TabsTrigger
                value="user"
                className="flex h-full items-center justify-center gap-2 rounded-xl text-sm font-medium"
              >
                <User className="size-4" />
                {t('mode.user')}
              </TabsTrigger>
              <TabsTrigger
                value="apikey"
                className="flex h-full items-center justify-center gap-2 rounded-xl text-sm font-medium"
              >
                <KeyRound className="size-4" />
                {t('mode.apikey')}
              </TabsTrigger>
            </TabsList>

            <form onSubmit={handleSubmit} className="mt-6 space-y-5">
              <TabsContent value="user" className="space-y-4" style={{ overflow: 'visible' }}>
                <Field>
                  <FieldLabel htmlFor="username">{t('username')}</FieldLabel>
                  <Input
                    id="username"
                    type="text"
                    placeholder={t('usernamePlaceholder')}
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    required={mode === 'user'}
                    disabled={isPending}
                    className="h-10 rounded-xl"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="password">{t('password')}</FieldLabel>
                  <Input
                    id="password"
                    type="password"
                    placeholder={t('passwordPlaceholder')}
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    required={mode === 'user'}
                    disabled={isPending}
                    className="h-10 rounded-xl"
                  />
                </Field>
                <Field orientation="horizontal" data-disabled={isPending} className="pt-0.5">
                  <Checkbox
                    id="trust-device"
                    checked={trustDevice}
                    onCheckedChange={(checked) => setTrustDevice(checked === true)}
                    disabled={isPending}
                  />
                  <FieldLabel htmlFor="trust-device" className="cursor-pointer text-muted-foreground">
                    {t('trustDevice')}
                  </FieldLabel>
                </Field>
              </TabsContent>

              <TabsContent value="apikey" style={{ overflow: 'visible' }}>
                <Field>
                  <FieldLabel htmlFor="apikey">{t('apikey')}</FieldLabel>
                  <Input
                    id="apikey"
                    type="password"
                    placeholder={t('apikeyPlaceholder')}
                    value={apiKey}
                    onChange={(e) => setApiKey(e.target.value)}
                    required={mode === 'apikey'}
                    disabled={isPending}
                    className="h-10 rounded-xl font-mono"
                  />
                </Field>
              </TabsContent>

              {error && (
                <div className="flex items-start gap-2 rounded-xl border border-destructive/30 bg-destructive/10 px-3 py-2.5 text-xs text-destructive">
                  <AlertCircle className="mt-0.5 size-4 shrink-0" />
                  <span className="leading-relaxed">{error}</span>
                </div>
              )}

              <Button type="submit" disabled={isPending} className="h-10 w-full rounded-xl font-semibold">
                {isPending ? t('button.loading') : t('button.submit')}
              </Button>
            </form>
          </Tabs>
        </div>
      </div>

      {docsOpen && typeof document !== 'undefined' && createPortal(
        <div className="fixed inset-0 z-50 flex items-center justify-center p-3 sm:p-6">
          <div className="absolute inset-0 bg-slate-950/55 backdrop-blur-md dark:bg-black/75" onClick={() => setDocsOpen(false)} />
          <div
            role="dialog"
            aria-modal="true"
            className="relative z-10 flex max-h-[90dvh] w-full max-w-5xl flex-col overflow-hidden rounded-3xl border border-border/80 bg-background/95 shadow-2xl backdrop-blur-2xl"
          >
            <div className="flex shrink-0 items-center justify-between gap-3 border-b border-border/70 px-5 py-3.5">
              <div className="flex items-center gap-2.5">
                <BookOpen className="size-4.5 text-primary" />
                <span className="text-base font-bold tracking-tight">{tDocs('title')}</span>
              </div>
              <button
                type="button"
                onClick={() => setDocsOpen(false)}
                aria-label="Close"
                className="flex size-8 items-center justify-center rounded-xl text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
              >
                <X className="size-4" />
              </button>
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-4 sm:p-5">
              <ApiDocsContent embedded />
            </div>
          </div>
        </div>,
        document.body,
      )}
    </div>
  )
}
