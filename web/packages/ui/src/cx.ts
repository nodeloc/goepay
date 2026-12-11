export type ClassValue = string | false | null | undefined;

/** 拼接 className，忽略假值。 */
export function cx(...parts: ClassValue[]): string {
  let out = '';
  for (const p of parts) if (p) out += (out ? ' ' : '') + p;
  return out;
}
