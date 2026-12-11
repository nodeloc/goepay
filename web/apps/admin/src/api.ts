import { ApiError, createClient, createQueryClient, sessionQueryKey, type ApiClient, type RequestOptions } from '@goepay/ui';
import { formDialog, type DialogField } from './components/FormDialog';
import { CODE_REAUTH_REQUIRED, FIELD_PASSWORD, FIELD_TOTP, canCarryReauth, graceText, keepPromptOpen, reauthHint, withReauth, type ReauthHint } from './lib/reauth';

/** 管理后台 API 前缀（docs/architecture.md 7.2）。 */
export const API_BASE = '/admin/api';

export const queryClient = createQueryClient();

const raw = createClient({
  base: API_BASE,
  onUnauthorized: () => queryClient.setQueryData(sessionQueryKey(API_BASE), null),
});

const T = {
  title: '确认身份',
  desc: (grace: string) => `该操作需要验证你的登录密码。${grace ? `验证通过后 ${grace}内，本次登录的同类操作不再询问。` : ''}`,
  descAlways: '管理员账号管理属于最高风险操作，每次都需要验证你的登录密码。',
  password: '你的登录密码',
  passwordHelp: '输入当前登录的管理员账号的密码，不是被操作对象的密码',
  totp: '你的动态验证码',
  totpHelp: '你的账号已开启二次验证：请输入验证器 App 上的 6 位数字',
  totpBad: '请输入 6 位数字',
  submit: '验证并继续',
  cancelled: '已取消：该操作需要验证你的登录密码',
};

/** 密码框的提交结果：重发成功的返回值，或与二次验证无关、需要交回原页面处理的错误。 */
type Settled<T> = { ok: true; value: T } | { ok: false; error: unknown };

function promptFields(hint: ReauthHint): DialogField[] {
  const fields: DialogField[] = [{ name: FIELD_PASSWORD, label: T.password, type: 'password', required: true, autoComplete: 'current-password', help: T.passwordHelp }];
  if (hint.totpRequired) {
    fields.push({
      name: FIELD_TOTP,
      label: T.totp,
      required: true,
      maxLength: 6,
      autoComplete: 'one-time-code',
      help: T.totpHelp,
      validate: (v) => (typeof v === 'string' && /^\d{6}$/.test(v.trim()) ? undefined : T.totpBad),
    });
  }
  return fields;
}

// 同一时刻只弹一个密码框：并发的敏感请求排队，前一个验证通过后（宽限期内）后面的直接重发
let gate: Promise<unknown> = Promise.resolve();
let active = 0;

/**
 * 「输入密码确认」流程：接口回「需要二次验证」时弹出密码框，把密码（及动态码）并入原请求体重发。
 * 密码 / 动态码不对时密码框保持打开；其余结果（成功或业务错误）关闭密码框并交还给调用方，
 * 所以各页面不需要为二次验证写任何代码。取消时抛出一条可直接展示的错误。
 */
function confirmAndRetry<R>(method: string, path: string, opts: RequestOptions, first: ReauthHint): Promise<R> {
  const waited = active > 0;
  active++;
  const run = async (): Promise<R> => {
    let hint = first;
    if (waited && !hint.everyTime) {
      // 排队期间别的请求可能已经完成验证：先原样重发一次
      try {
        return await raw.request<R>(method, path, opts);
      } catch (err) {
        const again = reauthHint(err);
        if (!again) throw err;
        hint = again;
      }
    }
    for (;;) {
      const askTotp = hint.totpRequired;
      const r = await formDialog<Settled<R>>({
        title: T.title,
        description: hint.everyTime ? T.descAlways : T.desc(graceText(hint.graceSeconds)),
        tone: 'danger',
        submitText: T.submit,
        fields: promptFields(hint),
        onSubmit: async (v): Promise<Settled<R>> => {
          try {
            const body = withReauth(opts.body, String(v[FIELD_PASSWORD] ?? ''), askTotp ? String(v[FIELD_TOTP] ?? '') : undefined);
            return { ok: true, value: await raw.request<R>(method, path, { ...opts, body }) };
          } catch (err) {
            // 密码对了但还缺动态码（后端验过密码之后才知道要不要）：换成带动态码的密码框
            if (!askTotp && reauthHint(err)?.totpRequired) return { ok: false, error: err };
            if (keepPromptOpen(err)) throw err;
            return { ok: false, error: err };
          }
        },
      });
      if (!r) throw new ApiError(403, CODE_REAUTH_REQUIRED, T.cancelled);
      if (r.ok) return r.value;
      const need = reauthHint(r.error);
      if (!need || askTotp) throw r.error;
      hint = need;
    }
  };
  const p = gate.then(run, run).finally(() => {
    active--;
  });
  gate = p.catch(() => undefined);
  return p;
}

async function request<R = unknown>(method: string, path: string, opts: RequestOptions = {}): Promise<R> {
  try {
    return await raw.request<R>(method, path, opts);
  } catch (err) {
    const hint = reauthHint(err);
    if (!hint || !canCarryReauth(opts.body)) throw err;
    return confirmAndRetry<R>(method, path, opts, hint);
  }
}

/**
 * 全站共用的 API 客户端。页面里通过 `useApi()` 取，或直接 import。
 * - 任意接口返回 401 时把会话置空，RequireAuth 会带着当前地址跳到登录页；
 * - 接口要求二次验证（业务码 1101）时统一弹出密码框并重发，见 confirmAndRetry。
 */
export const api: ApiClient = {
  ...raw,
  request,
  get: (path, params, opts) => request('GET', path, { ...opts, params }),
  post: (path, body, opts) => request('POST', path, { ...opts, body }),
  put: (path, body, opts) => request('PUT', path, { ...opts, body }),
  patch: (path, body, opts) => request('PATCH', path, { ...opts, body }),
  delete: (path, opts) => request('DELETE', path, opts),
};
