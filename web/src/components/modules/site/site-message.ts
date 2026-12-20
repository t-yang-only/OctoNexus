export type SiteMessageTranslator = (key: string, values?: Record<string, string | number>) => string;

const exactSiteMessageKeys: Record<string, string> = {
    'invalid json format': 'errors.invalidJson',
    'site import invalid json': 'errors.invalidJson',
    'site import empty payload': 'errors.emptyPayload',
    'site import no recognizable all api hub payload sections': 'errors.unrecognizedAllAPIHub',
    'site import no recognizable metapi accounts section': 'errors.unrecognizedMetapi',
    'site import no importable all api hub site account data': 'errors.noImportableAllAPIHub',
    'site import no importable metapi site account data': 'errors.noImportableMetapi',
};

const missingGroupKeyNoUsableKeyPattern =
    /^site sync requires a key for group "([^"]+)"; create a key for that group on the site and sync again$/i;
const missingGroupKeyFallbackPattern =
    /^site sync could not resolve models for group "([^"]+)"; create a key for that group on the site and sync again$/i;

// translateSiteMessage 将后端稳定错误文案映射为当前语言的提示，未知文案原样返回。
export function translateSiteMessage(
    t: SiteMessageTranslator,
    message: string | null | undefined,
): string {
    const raw = typeof message === 'string' ? message.trim() : '';
    if (!raw) return '';

    const exactKey = exactSiteMessageKeys[raw.toLowerCase()];
    if (exactKey) return t(exactKey);

    const noUsableKeyMatch = raw.match(missingGroupKeyNoUsableKeyPattern);
    if (noUsableKeyMatch) {
        return t('errors.missingGroupKey', { groupKey: noUsableKeyMatch[1] });
    }

    const fallbackMatch = raw.match(missingGroupKeyFallbackPattern);
    if (fallbackMatch) {
        return t('errors.missingGroupModelsOrKey', { groupKey: fallbackMatch[1] });
    }

    return raw;
}
