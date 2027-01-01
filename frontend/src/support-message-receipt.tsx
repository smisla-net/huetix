import { Check, CheckCheck } from 'lucide-react';
import type { Transcript } from './owner-cookie/checkout-support-inbox';
import type { Lang } from './locale';
import type { SupportReceipts } from './owner-support-read';

// Read-only delivery receipt for outgoing support messages. No inferred states when
// the optional v2 owner route, selection or message evidence is unavailable.
export function SupportMessageReceipt({ snapshot, message, lang }: {
  snapshot?: SupportReceipts; message: Transcript[number]; lang: Lang;
}) {
  const state = snapshot?.delivery(message);
  if (!state) return null;
  const read = state === 'read';
  const t = (ru: string, en: string, zh: string) => lang === 'ru' ? ru : lang === 'en' ? en : zh;
  const label = read ? t('Прочитано', 'Read', '已读') : t('Отправлено', 'Sent', '已发送');
  return <span className={'support-channel-receipt ' + (read ? 'is-read' : '')} data-message-state={state}
    role="img" title={label} aria-label={label}>
    {read ? <CheckCheck size={14}/> : <Check size={14}/>}
  </span>;
}
