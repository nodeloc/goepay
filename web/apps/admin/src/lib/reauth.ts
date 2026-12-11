import { ApiError } from '@goepay/ui';

/**
 * 敏感操作二次验证的纯逻辑部分（弹窗与重发在 api.ts）。
 *
 * 后端对动钱、改通道密钥、改关键配置、管理管理员账号这类接口要求再次输入本人登录密码
 * （docs/CONSOLE_API_ADMIN.md「敏感操作二次验证」）：
 * - 没带密码且不在宽限期内：HTTP 403 + 业务码 `CODE_REAUTH_REQUIRED`，data 说明要不要动态码；
 * - 密码 / 动态码错误：HTTP 422 + 业务码 `CODE_REAUTH_FAILED`。
 */
export const CODE_REAUTH_REQUIRED = 1006;
export const CODE_REAUTH_FAILED = 1007;
/** 登录失败次数过多被锁定（HTTP 429）；二次验证与登录共用同一套阶梯锁定 */
const STATUS_LOCKED = 429;

/** 请求体里携带二次验证信息的字段名（后端在交给处理函数前会摘掉）。 */
export const FIELD_PASSWORD = 'admin_password';
export const FIELD_TOTP = 'admin_totp';

export interface ReauthHint {
  /** 除密码外还要输入本人的动态验证码 */
  totpRequired: boolean;
  /** 该操作每次都要验证（没有宽限期） */
  everyTime: boolean;
  /** 验证通过后多少秒内免再次输入；0 表示没有宽限期 */
  graceSeconds: number;
}

/** 从接口错误里取出「需要二次验证」的提示；不是这种错误时返回 null。 */
export function reauthHint(err: unknown): ReauthHint | null {
  if (!(err instanceof ApiError) || err.code !== CODE_REAUTH_REQUIRED) return null;
  const d = err.data && typeof err.data === 'object' ? (err.data as Record<string, unknown>) : {};
  return {
    totpRequired: d.totp_required === true,
    everyTime: d.every_time === true,
    graceSeconds: typeof d.grace_seconds === 'number' && d.grace_seconds > 0 ? d.grace_seconds : 0,
  };
}

/** 请求体能否并入二次验证字段：只支持 JSON 对象或空请求体（FormData、数组等原样报错）。 */
export function canCarryReauth(body: unknown): boolean {
  if (body === undefined || body === null) return true;
  if (typeof FormData !== 'undefined' && body instanceof FormData) return false;
  return typeof body === 'object' && !Array.isArray(body);
}

/** 把密码（及动态码）并入请求体；不改动传入的对象。 */
export function withReauth(body: unknown, password: string, totp?: string): Record<string, unknown> {
  const out: Record<string, unknown> = { ...((body ?? {}) as Record<string, unknown>), [FIELD_PASSWORD]: password };
  const code = totp?.trim();
  if (code) out[FIELD_TOTP] = code;
  return out;
}

/**
 * 重发失败后密码框是否保持打开让操作者重输：密码 / 动态码不对、还缺动态码、被临时锁定。
 * 其余错误（参数错误、余额不足…）与二次验证无关，关掉密码框交给原来的页面处理。
 */
export function keepPromptOpen(err: unknown): boolean {
  if (!(err instanceof ApiError)) return false;
  return err.code === CODE_REAUTH_FAILED || err.code === CODE_REAUTH_REQUIRED || err.status === STATUS_LOCKED;
}

/** 宽限期的人话描述，如「5 分钟」。 */
export function graceText(seconds: number): string {
  if (seconds <= 0) return '';
  return seconds % 60 === 0 ? `${seconds / 60} 分钟` : `${seconds} 秒`;
}
