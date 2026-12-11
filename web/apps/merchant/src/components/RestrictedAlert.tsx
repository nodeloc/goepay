import { Alert, TextLink, formatTime } from '@goepay/ui';
import { RESTRICT_TEXT } from '../lib/format';
import type { Restriction } from '../types';

const T = {
  title: '部分功能已被平台暂停',
  line: (feature: string, reasons: string) => `${feature}：${reasons}`,
  since: (t: string) => `（${t} 起）`,
  restore: '条件满足后约 1 分钟内自动恢复。',
  realname: '去实名认证',
  deposit: '去缴纳保证金',
  sep: '、',
};

/**
 * 被平台规则自动关闭的功能（`GET /deposit`、`GET /realname` 的 `restricted`）：
 * 列出功能与原因，并给出对应的处理入口（当前页面就是处理入口时不再重复）。
 */
export function RestrictedAlert({ items, here }: { items: Restriction[] | undefined; here?: 'realname' | 'deposit' }) {
  if (!items || items.length === 0) return null;
  const reasons = new Set(items.flatMap((r) => r.reasons));
  return (
    <Alert
      tone="warning"
      title={T.title}
      action={
        <span className="mc-form-actions">
          {reasons.has('realname') && here !== 'realname' && <TextLink to="/account/certification">{T.realname}</TextLink>}
          {reasons.has('deposit') && here !== 'deposit' && <TextLink to="/deposit">{T.deposit}</TextLink>}
        </span>
      }
    >
      <ul className="mc-plain-list">
        {items.map((r) => (
          <li key={r.feature}>
            {T.line(RESTRICT_TEXT.feature[r.feature] ?? r.feature, r.reasons.map((x) => RESTRICT_TEXT.reason[x] ?? x).join(T.sep))}
            <span className="mc-hint-inline">{T.since(formatTime(r.since))}</span>
          </li>
        ))}
      </ul>
      {T.restore}
    </Alert>
  );
}
