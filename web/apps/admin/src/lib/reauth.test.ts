import { ApiError } from '@goepay/ui';
import { describe, expect, it } from 'vitest';
import { CODE_REAUTH_FAILED, CODE_REAUTH_REQUIRED, canCarryReauth, graceText, keepPromptOpen, reauthHint, withReauth } from './reauth';

describe('reauthHint', () => {
  it('只认「需要二次验证」的业务码', () => {
    expect(reauthHint(new ApiError(403, 403, '没有权限'))).toBeNull();
    expect(reauthHint(new ApiError(422, CODE_REAUTH_FAILED, '登录密码不正确'))).toBeNull();
    // 交易核心的 1101（订单已关闭）等业务码与二次验证无关，不能弹密码框
    expect(reauthHint(new ApiError(422, 1101, '订单已关闭'))).toBeNull();
    expect(CODE_REAUTH_REQUIRED).toBe(1006);
    expect(CODE_REAUTH_FAILED).toBe(1007);
    expect(reauthHint(new Error('x'))).toBeNull();
    expect(reauthHint(null)).toBeNull();
  });

  it('解析 data 里的提示', () => {
    const err = new ApiError(403, CODE_REAUTH_REQUIRED, '该操作需要验证你的登录密码', { reauth: true, totp_required: false, every_time: false, grace_seconds: 300 });
    expect(reauthHint(err)).toEqual({ totpRequired: false, everyTime: false, graceSeconds: 300 });
    const always = new ApiError(403, CODE_REAUTH_REQUIRED, 'x', { reauth: true, totp_required: true, every_time: true, grace_seconds: 0 });
    expect(reauthHint(always)).toEqual({ totpRequired: true, everyTime: true, graceSeconds: 0 });
  });

  it('data 缺失或形状不对时取保守默认值', () => {
    expect(reauthHint(new ApiError(403, CODE_REAUTH_REQUIRED, 'x'))).toEqual({ totpRequired: false, everyTime: false, graceSeconds: 0 });
    expect(reauthHint(new ApiError(403, CODE_REAUTH_REQUIRED, 'x', { totp_required: 'yes', grace_seconds: '300' }))).toEqual({ totpRequired: false, everyTime: false, graceSeconds: 0 });
  });
});

describe('withReauth', () => {
  it('并入密码，不改动原对象', () => {
    const body = { amount: '1.00' };
    expect(withReauth(body, 'pw')).toEqual({ amount: '1.00', admin_password: 'pw' });
    expect(body).toEqual({ amount: '1.00' });
  });

  it('空请求体也能带密码（DELETE、无参数 POST）', () => {
    expect(withReauth(undefined, 'pw')).toEqual({ admin_password: 'pw' });
    expect(withReauth(null, 'pw')).toEqual({ admin_password: 'pw' });
  });

  it('密码原样发送，动态码去掉空白、为空时不带', () => {
    expect(withReauth({}, ' p w ', ' 123456 ')).toEqual({ admin_password: ' p w ', admin_totp: '123456' });
    expect(withReauth({}, 'pw', '  ')).toEqual({ admin_password: 'pw' });
  });
});

describe('canCarryReauth', () => {
  it('只支持 JSON 对象或空请求体', () => {
    expect(canCarryReauth(undefined)).toBe(true);
    expect(canCarryReauth(null)).toBe(true);
    expect(canCarryReauth({ a: 1 })).toBe(true);
    expect(canCarryReauth([1, 2])).toBe(false);
    expect(canCarryReauth('raw')).toBe(false);
    expect(canCarryReauth(new FormData())).toBe(false);
  });
});

describe('keepPromptOpen', () => {
  it('密码 / 动态码相关的失败保持密码框打开', () => {
    expect(keepPromptOpen(new ApiError(422, CODE_REAUTH_FAILED, '登录密码不正确'))).toBe(true);
    expect(keepPromptOpen(new ApiError(403, CODE_REAUTH_REQUIRED, '请输入动态验证码'))).toBe(true);
    expect(keepPromptOpen(new ApiError(429, 1003, '登录失败次数过多'))).toBe(true);
  });

  it('其它错误交还给原页面', () => {
    expect(keepPromptOpen(new ApiError(422, 422, '余额不足'))).toBe(false);
    expect(keepPromptOpen(new ApiError(403, 403, '没有权限'))).toBe(false);
    expect(keepPromptOpen(new ApiError(0, -1, '网络错误'))).toBe(false);
    expect(keepPromptOpen(new Error('x'))).toBe(false);
  });
});

describe('graceText', () => {
  it('整分钟按分钟显示', () => {
    expect(graceText(300)).toBe('5 分钟');
    expect(graceText(90)).toBe('90 秒');
    expect(graceText(0)).toBe('');
  });
});
