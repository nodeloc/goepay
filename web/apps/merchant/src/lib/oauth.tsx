import { Alert, Button, Modal, QRCode, errorMessage, sessionQueryKey, useApi, type ApiClient } from '@goepay/ui';
import { useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { MerchantSession } from '../session';
import type { OAuthFinish, OAuthProvider, OAuthStart } from '../types';
import { CODE, isCode } from './format';

/**
 * 第三方快捷登录 / 绑定（docs/CONSOLE_API_MERCHANT.md 14.6）的前端公共部分：
 * 发起、扫码轮询、兑换结果、把登录结果写入会话。
 */

export const PROVIDER_NAME: Record<OAuthProvider, string> = { wechat: '微信', alipay: '支付宝' };
/** PayMethod 组件用的支付方式名（借用其品牌色标记） */
export const PROVIDER_MARK: Record<OAuthProvider, string> = { wechat: 'wxpay', alipay: 'alipay' };

/** SPA 的 basename（/merchant），用于把服务端带回的 `next`（/merchant/...）换成路由地址。 */
const BASENAME = import.meta.env.BASE_URL.replace(/\/$/, '');

/** 站内路由地址 → 服务端要求的 `next`（以 /merchant/ 开头）。 */
export const toServerNext = (path: string): string => `${BASENAME}${path.startsWith('/') ? path : `/${path}`}`;

/** 服务端带回的 `next`（/merchant/...）→ 站内路由地址；不合法时返回 fallback。 */
export function fromServerNext(next: string | undefined, fallback = '/'): string {
  if (!next || !next.startsWith(`${BASENAME}/`) || next.startsWith('//')) return fallback;
  const p = next.slice(BASENAME.length);
  return p.startsWith('/login') || p.startsWith('/oauth/') ? fallback : p;
}

/** 登录成功的响应（与 `GET /auth/session` 相同）写入会话缓存，RequireAuth 随即放行。 */
export function applyLogin(qc: QueryClient, api: ApiClient, data: { merchant?: unknown; permissions?: string[]; csrf_token?: string }) {
  const s = { merchant: data.merchant, permissions: data.permissions ?? [], csrf_token: data.csrf_token ?? '' } as MerchantSession;
  api.setCsrfToken(s.csrf_token || null);
  qc.setQueryData(sessionQueryKey(api.base), s);
}

export function useApplyLogin() {
  const api = useApi();
  const qc = useQueryClient();
  return useCallback((data: { merchant?: unknown; permissions?: string[]; csrf_token?: string }) => applyLogin(qc, api, data), [qc, api]);
}

/** 发起快捷登录（不需要登录）。 */
export const startLogin = (api: ApiClient, provider: OAuthProvider, next?: string) =>
  api.post<OAuthStart>(`/auth/oauth/${provider}/start`, next ? { next: toServerNext(next) } : {}, { skipAuthRedirect: true });

/** 发起绑定（需要登录 + 登录密码）。 */
export const startBind = (api: ApiClient, provider: OAuthProvider, password: string) =>
  api.post<OAuthStart>(`/account/oauth/${provider}/bind`, { password, next: toServerNext('/account/security') });

/** 兑换结果（一次性，pending 除外）。 */
export const finish = (api: ApiClient, state: string) => api.post<OAuthFinish>('/auth/oauth/finish', { state }, { skipAuthRedirect: true });

// 回调页在 StrictMode 下会挂载两次：同一个 state 只兑换一次，第二次复用同一个结果
const finishing = new Map<string, Promise<OAuthFinish>>();
export function finishOnce(api: ApiClient, state: string): Promise<OAuthFinish> {
  let p = finishing.get(state);
  if (!p) {
    p = finish(api, state);
    finishing.set(state, p);
    // pending 可以再次兑换：结果出来后允许下一次调用重新请求
    void p.then(
      (r) => {
        if (r.status === 'pending') finishing.delete(state);
      },
      () => finishing.delete(state),
    );
  }
  return p;
}

const T = {
  scanTitle: (p: string) => `${p}扫码登录`,
  bindTitle: (p: string) => `绑定${p}`,
  scanTip: (p: string) => `请使用手机${p}扫描二维码，并在手机上确认。`,
  qrLabel: (p: string) => `${p}授权二维码`,
  waiting: '等待扫码确认…',
  expired: '二维码已过期',
  refresh: '刷新二维码',
  close: '取消',
  paused: '页面在后台时暂停检查，回到此页后自动继续。',
};

export interface OAuthQrDialogProps {
  provider: OAuthProvider;
  /** 发起接口的返回（qrcode = true） */
  start: OAuthStart;
  /** login 登录；bind 绑定 */
  purpose: 'login' | 'bind';
  /** 收到 pending 以外的结果（或 finish 报错）时调用，弹窗随即由调用方关闭 */
  onResult: (res: OAuthFinish) => void;
  onError: (err: unknown) => void;
  /** 二维码过期后点「刷新」：重新发起并返回新的 start；返回 null 表示调用方自行处理（如绑定需要重新验证密码） */
  onRestart: () => Promise<OAuthStart | null>;
  onClose: () => void;
}

/**
 * 扫码弹窗（14.6「轮询建议」）：每 2 秒兑换一次结果，收到非 pending 即停止；
 * 页面隐藏时暂停；到期（expires_in）或收到 400/1201 后显示「二维码已过期，点击刷新」。
 */
export function OAuthQrDialog({ provider, start, purpose, onResult, onError, onRestart, onClose }: OAuthQrDialogProps) {
  const api = useApi();
  const [cur, setCur] = useState(start);
  // 已过期的 state（刷新后换了新的 state 即自动恢复）
  const [expiredState, setExpiredState] = useState<string | null>(null);
  const expired = expiredState === cur.state;
  const [restarting, setRestarting] = useState(false);
  const [hidden, setHidden] = useState(() => document.visibilityState === 'hidden');
  const [error, setError] = useState<string | null>(null);
  const cb = useRef({ onResult, onError });
  useEffect(() => {
    cb.current = { onResult, onError };
  });
  const name = PROVIDER_NAME[provider];

  useEffect(() => {
    const onVis = () => setHidden(document.visibilityState === 'hidden');
    document.addEventListener('visibilitychange', onVis);
    return () => document.removeEventListener('visibilitychange', onVis);
  }, []);

  // 到期计时
  useEffect(() => {
    const t = window.setTimeout(() => setExpiredState(cur.state), Math.max(30, cur.expires_in) * 1000);
    return () => window.clearTimeout(t);
  }, [cur]);

  // 轮询
  useEffect(() => {
    if (expired || hidden) return;
    let stop = false;
    let timer = 0;
    const tick = async () => {
      try {
        const res = await finish(api, cur.state);
        if (stop) return;
        if (res.status === 'pending') {
          timer = window.setTimeout(() => void tick(), 2000);
          return;
        }
        cb.current.onResult(res);
      } catch (err) {
        if (stop) return;
        if (isCode(err, CODE.oauthState)) setExpiredState(cur.state);
        else {
          setError(errorMessage(err));
          cb.current.onError(err);
        }
      }
    };
    timer = window.setTimeout(() => void tick(), 2000);
    return () => {
      stop = true;
      window.clearTimeout(timer);
    };
  }, [api, cur, expired, hidden]);

  const restart = async () => {
    setRestarting(true);
    setError(null);
    try {
      const next = await onRestart();
      if (next) setCur(next);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setRestarting(false);
    }
  };

  return (
    <Modal open onClose={onClose} title={purpose === 'bind' ? T.bindTitle(name) : T.scanTitle(name)} width={380} closeOnScrim={false} footer={<Button onClick={onClose}>{T.close}</Button>}>
      <div className="mc-qr" aria-live="polite">
        <div className={expired ? 'mc-qr-expired' : undefined}>
          <QRCode value={cur.authorize_url} size={220} label={T.qrLabel(name)} />
          {expired && (
            <div className="mc-qr-mask">
              <span>{T.expired}</span>
              <Button size="sm" variant="primary" icon="refresh" loading={restarting} onClick={() => void restart()}>
                {T.refresh}
              </Button>
            </div>
          )}
        </div>
        <span className="mc-kv-desc">{T.scanTip(name)}</span>
        {!expired && <span className="mc-hint">{hidden ? T.paused : T.waiting}</span>}
        {error && <Alert tone="danger">{error}</Alert>}
      </div>
    </Modal>
  );
}
