import { Button, FormField, Input, errorMessage, toast, useApi } from '@goepay/ui';
import { useEffect, useState } from 'react';
import { isMobile } from '../lib/format';

const T = {
  phone: '手机号',
  phonePlaceholder: '11 位中国大陆手机号',
  phoneInvalid: '请输入 11 位手机号',
  code: '短信验证码',
  codePlaceholder: '6 位验证码',
  send: '获取验证码',
  resend: (s: number) => `${s} 秒后重发`,
  sent: '验证码已发送，请查收短信',
};

export const SMS_TEXT = { phoneInvalid: T.phoneInvalid };

export interface SmsCodeFieldsProps {
  /** 发码场景，原样传给 `POST /auth/send-code`（14.2） */
  scene: 'register' | 'login' | 'reset' | 'bind';
  phone: string;
  onPhoneChange: (v: string) => void;
  code: string;
  onCodeChange: (v: string) => void;
  errors: { phone?: string | null; code?: string | null };
  /** 点「获取验证码」时手机号不合法 */
  onPhoneInvalid: (msg: string) => void;
  /** 登录 / 注册页用大号控件 */
  size?: 'lg';
  disabled?: boolean;
  autoFocus?: boolean;
  phoneLabel?: string;
  /** 发码前的额外校验（如「新号码不能与当前相同」），返回错误文案则不发送 */
  checkPhone?: (phone: string) => string | null;
}

/** 「手机号 + 短信验证码（带发送按钮与 60 秒倒计时）」两个表单项。 */
export function SmsCodeFields({ scene, phone, onPhoneChange, code, onCodeChange, errors, onPhoneInvalid, size, disabled, autoFocus, phoneLabel = T.phone, checkPhone }: SmsCodeFieldsProps) {
  const api = useApi();
  const [left, setLeft] = useState(0);
  const [sending, setSending] = useState(false);

  useEffect(() => {
    if (left <= 0) return;
    const t = window.setTimeout(() => setLeft((n) => n - 1), 1000);
    return () => window.clearTimeout(t);
  }, [left]);

  const send = async () => {
    if (!isMobile(phone)) {
      onPhoneInvalid(T.phoneInvalid);
      return;
    }
    const extra = checkPhone?.(phone.trim());
    if (extra) {
      onPhoneInvalid(extra);
      return;
    }
    setSending(true);
    try {
      await api.post('/auth/send-code', { phone: phone.trim(), scene }, { skipAuthRedirect: scene !== 'bind' });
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
      <FormField label={phoneLabel} error={errors.phone} required={size !== 'lg'}>
        <Input
          size={size}
          icon="user"
          type="tel"
          name="phone"
          inputMode="numeric"
          autoComplete="tel-national"
          maxLength={11}
          placeholder={T.phonePlaceholder}
          autoFocus={autoFocus}
          data-autofocus={autoFocus ? true : undefined}
          disabled={disabled}
          value={phone}
          onValueChange={(v) => onPhoneChange(v.replace(/\D/g, ''))}
        />
      </FormField>
      <FormField label={T.code} error={errors.code} required={size !== 'lg'}>
        <div className="gp-inline">
          <Input
            size={size}
            icon="shield"
            name="sms_code"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            placeholder={T.codePlaceholder}
            disabled={disabled}
            value={code}
            onValueChange={(v) => onCodeChange(v.replace(/\D/g, ''))}
            wrapStyle={{ flex: 1, minWidth: 0 }}
          />
          <Button size={size} loading={sending} disabled={left > 0 || disabled} onClick={() => void send()} style={{ minWidth: size ? 112 : 104 }}>
            {left > 0 ? T.resend(left) : T.send}
          </Button>
        </div>
      </FormField>
    </>
  );
}
