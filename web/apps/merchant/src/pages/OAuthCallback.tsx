import { Alert, AuthHead, AuthLayout, Button, ButtonLink, Icon, Loading, errorMessage, toast, useApi, useSession } from '@goepay/ui';
import { useEffect, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { PROVIDER_NAME, finishOnce, fromServerNext, useApplyLogin } from '../lib/oauth';
import type { OAuthFinish } from '../types';
import { BRAND_TEXT, brandFooter } from './auth/shared';

const T = {
  working: '正在完成授权…',
  failTitle: '授权未完成',
  failGeneric: '授权失败，请重新发起。',
  pendingTitle: '授权尚未完成',
  pendingSub: '没有收到第三方的授权结果。如果已经在第三方页面确认，请稍后点击「重试」。',
  retry: '重试',
  backLogin: '返回登录',
  backSecurity: '返回安全设置',
  missing: '缺少授权参数，请重新发起登录。',
  bound: (p: string) => `已绑定${p}`,
};

/**
 * 回调地址里 `error` 的固定代号 → 文案（后端 ext_oauth.go 的 oauthErrorCode）。
 * 地址栏里的内容任何人都能构造，绝不原样显示：不认识的代号一律按 failed 处理。
 */
const OAUTH_ERRORS: Record<string, string> = {
  state: '登录请求已失效，请重新发起。',
  closed: '该快捷登录方式未开放。',
  upstream: '第三方授权失败，请稍后重试。',
  provider: '不支持的登录方式。',
};

const oauthError = (code: string): string => (Object.hasOwn(OAUTH_ERRORS, code) ? OAUTH_ERRORS[code] : undefined) ?? T.failGeneric;

/**
 * `/oauth/callback`：第三方授权后跳回同一浏览器时落到这里（14.6「SPA 新路由」）。
 * 有 `error`（固定代号）按代号展示原因；否则兑换结果（`POST /auth/oauth/finish`），按结果登录、转到登录页继续，或回到安全设置。
 */
export default function OAuthCallback() {
  const api = useApi();
  const navigate = useNavigate();
  const applyLogin = useApplyLogin();
  const { status } = useSession();
  const [sp] = useSearchParams();
  const state = sp.get('state') ?? '';
  const error = sp.get('error');
  const [fail, setFail] = useState<{ msg: string; bind: boolean } | null>(error != null ? { msg: oauthError(error), bind: false } : !state ? { msg: T.missing, bind: false } : null);
  const [pending, setPending] = useState<OAuthFinish | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    // 等会话探测完成：绑定流程的 finish 需要带当前会话的 CSRF 令牌
    if (error != null || !state || status === 'loading') return;
    let live = true;
    finishOnce(api, state).then(
      (res) => {
        if (!live) return;
        const name = PROVIDER_NAME[res.provider] ?? '';
        switch (res.status) {
          case 'login':
            applyLogin(res);
            navigate(fromServerNext(res.next), { replace: true });
            break;
          case 'totp':
          case 'unbound':
            navigate('/login', { replace: true, state: { oauth: res } });
            break;
          case 'bound':
            toast.success(T.bound(name));
            navigate(fromServerNext(res.next, '/account/security'), { replace: true });
            break;
          case 'pending':
            setPending(res);
            break;
          default:
            setFail({ msg: res.message || T.failTitle, bind: res.purpose === 'bind' });
        }
      },
      (err: unknown) => {
        if (live) setFail({ msg: errorMessage(err), bind: false });
      },
    );
    return () => {
      live = false;
    };
  }, [api, applyLogin, navigate, state, error, status, attempt]);

  const back = (bind: boolean) =>
    bind || status === 'authenticated' ? (
      <ButtonLink to="/account/security" variant="primary" size="lg" block>
        {T.backSecurity}
      </ButtonLink>
    ) : (
      <ButtonLink to="/login" variant="primary" size="lg" block>
        {T.backLogin}
      </ButtonLink>
    );

  return (
    <AuthLayout headline={BRAND_TEXT.headline} description={BRAND_TEXT.description} features={BRAND_TEXT.features} footer={brandFooter()}>
      {fail ? (
        <div className="gp-auth-form" role="alert">
          <Icon name="x-circle" size={40} style={{ color: 'var(--danger-text)' }} />
          <AuthHead title={T.failTitle} />
          <Alert tone="danger">{fail.msg}</Alert>
          {back(fail.bind)}
        </div>
      ) : pending ? (
        <div className="gp-auth-form" role="status">
          <AuthHead title={T.pendingTitle} sub={T.pendingSub} />
          <Button
            size="lg"
            block
            icon="refresh"
            onClick={() => {
              setPending(null);
              setAttempt((n) => n + 1);
            }}
          >
            {T.retry}
          </Button>
          {back(pending.purpose === 'bind')}
        </div>
      ) : (
        <div className="gp-auth-form" role="status">
          <Loading>{T.working}</Loading>
        </div>
      )}
    </AuthLayout>
  );
}
