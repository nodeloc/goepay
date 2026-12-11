import { ApiError, type ApiClient, type QueryParams } from '@goepay/ui';

const T = { failed: '下载失败，请稍后重试', network: '网络异常，请检查网络后重试' };

/**
 * 以当前登录态下载文件（导出 CSV、收款码图片）。
 * 相比直接打开链接：出错时后端返回的是 JSON 错误信封，这里解析成 ApiError 交给调用方提示，
 * 而不是让用户在新窗口里看到一段 JSON。
 */
export async function downloadFile(api: ApiClient, path: string, params?: QueryParams, fallbackName = 'download'): Promise<void> {
  let res: Response;
  try {
    res = await fetch(api.url(path, params), { credentials: 'same-origin', headers: { Accept: '*/*' } });
  } catch {
    throw new ApiError(0, -1, T.network);
  }
  const type = res.headers.get('Content-Type') ?? '';
  if (!res.ok || type.startsWith('application/json')) {
    let msg = T.failed;
    let code = -1;
    try {
      const env = (await res.json()) as { code?: number; msg?: string };
      if (typeof env.msg === 'string' && env.msg) msg = env.msg;
      if (typeof env.code === 'number') code = env.code;
    } catch {
      /* 保留默认文案 */
    }
    const err = new ApiError(res.status, code, msg);
    // 会话失效：与其它接口一致，走统一的「跳登录」处理
    if (res.status === 401) api.notifyUnauthorized(err);
    throw err;
  }
  const blob = await res.blob();
  const name = filenameOf(res.headers.get('Content-Disposition')) ?? fallbackName;
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

function filenameOf(disposition: string | null): string | null {
  if (!disposition) return null;
  const star = /filename\*=(?:UTF-8'')?([^;]+)/i.exec(disposition);
  if (star) {
    try {
      return decodeURIComponent(star[1].trim().replace(/^"|"$/g, ''));
    } catch {
      /* 落到普通 filename */
    }
  }
  const plain = /filename="?([^";]+)"?/i.exec(disposition);
  return plain ? plain[1].trim() : null;
}
