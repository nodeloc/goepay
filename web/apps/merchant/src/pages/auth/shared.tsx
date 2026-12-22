import { Button, FormField, Input, errorMessage, toast, useApi } from '@goepay/ui';
import { useQuery } from '@tanstack/react-query';
import { useEffect, useState } from 'react';
import type { AuthConfig } from '../../types';

/** 登录 / 注册 / 找回密码三个页面共用的品牌面板文案。 */
export const BRAND_TEXT = {
  headline: ['一次接入，', '收款、结算、对账都在这里'],
  description: '支付宝、微信支付等多种支付方式统一接入。订单实时到账，余额自动结算，每一笔资金变动都有据可查。',
  features: ['一套接口对接多种支付方式', '订单、退款、结算全程可追踪', '密钥与登录均支持二次验证'],
};

export const brandFooter = () => `© ${new Date().getFullYear()} GoePay`;

const T = {
  email: '邮箱',
  emailInvalid: '请输入正确的邮箱地址',
  code: '邮箱验证码',
  codePlaceholder: '邮件中的验证码',
  codeHelp: '请在获取验证码的同一个浏览器里填写',
  send: '获取验证码',
  resend: (s: number) => `${s} 秒后重发`,
  sent: '验证码已发送，请查收邮件',
};

const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

export const isEmail = (v: string) => EMAIL_RE.test(v.trim());

/** 只接受站内相对路径，避免开放重定向。 */
export function safeRedirect(v: string | null): string {
  return v && v.startsWith('/') && !v.startsWith('//') && !v.startsWith('/login') ? v : '/';
}

/** 密码强度的最低要求（与后端校验保持一致：至少 8 位）。 */
export const PASSWORD_MIN = 8;

/**
 * 登录 / 注册 / 找回密码页用到的公开开关（`GET /auth/config`，不需要登录）。
 * 加载完成前返回 undefined：页面按「全部开放」渲染，拿到结果后再收起未开放的入口。
 */
export function useAuthConfig(): AuthConfig | undefined {
  const api = useApi();
  return useQuery<AuthConfig>({
    queryKey: [api.base, '/auth/config'],
    queryFn: ({ signal }) => api.get<AuthConfig>('/auth/config', undefined, { signal, skipAuthRedirect: true }),
    staleTime: 5 * 60_000,
  }).data;
}

export interface EmailCodeFieldsProps {
  /** 发码场景，原样传给 `POST /auth/send-code` */
  scene: 'register' | 'reset';
  email: string;
  onEmailChange: (v: string) => void;
  code: string;
  onCodeChange: (v: string) => void;
  errors: { email?: string; code?: string };
  /** 点「获取验证码」时邮箱不合法 */
  onEmailInvalid: (msg: string) => void;
  /** 是否需要邮箱验证码，默认 true；为 false 时只渲染邮箱一项 */
  withCode?: boolean;
  disabled?: boolean;
}

/**
 * 邮箱验证码的位数，与后端 account/codes.go 一致：找回密码至少 8 位（它单独就能换掉登录密码），其余场景至少 6 位；
 * 有人在反复猜某个邮箱的验证码时，后端改发 10 位。
 */
export const EMAIL_CODE_MAX = 10;
export const validEmailCode = (scene: 'register' | 'reset' | 'bind', code: string): boolean => code.length >= (scene === 'reset' ? 8 : 6) && code.length <= EMAIL_CODE_MAX;

/** 「邮箱 + 邮箱验证码（带发送按钮与倒计时）」两个表单项。 */
export function EmailCodeFields({ scene, email, onEmailChange, code, onCodeChange, errors, onEmailInvalid, withCode = true, disabled }: EmailCodeFieldsProps) {
  const api = useApi();
  const [left, setLeft] = useState(0);
  const [sending, setSending] = useState(false);

  useEffect(() => {
    if (left <= 0) return;
    const t = window.setTimeout(() => setLeft((n) => n - 1), 1000);
    return () => window.clearTimeout(t);
  }, [left]);

  const send = async () => {
    if (!isEmail(email)) {
      onEmailInvalid(T.emailInvalid);
      return;
    }
    setSending(true);
    try {
      await api.post('/auth/send-code', { email: email.trim(), scene }, { skipAuthRedirect: true });
      toast.success(T.sent);
      setLeft(60);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSending(false);
    }
  };

  return (
    <>
      <FormField label={T.email} error={errors.email}>
        <Input size="lg" icon="mail" type="email" name="email" autoComplete="email" autoCapitalize="none" spellCheck={false} autoFocus disabled={disabled} value={email} onValueChange={onEmailChange} />
      </FormField>
      {withCode && (
      <FormField label={T.code} error={errors.code} help={T.codeHelp}>
        <div className="gp-inline">
          <Input
            size="lg"
            icon="shield"
            name="email_code"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={EMAIL_CODE_MAX}
            placeholder={T.codePlaceholder}
            disabled={disabled}
            value={code}
            onValueChange={(v) => onCodeChange(v.replace(/\D/g, ''))}
            wrapStyle={{ flex: 1, minWidth: 0 }}
          />
          <Button size="lg" loading={sending} disabled={left > 0 || disabled} onClick={() => void send()} style={{ minWidth: 112 }}>
            {left > 0 ? T.resend(left) : T.send}
          </Button>
        </div>
      </FormField>
      )}
    </>
  );
}

export const EMAIL_TEXT = { emailInvalid: T.emailInvalid };
