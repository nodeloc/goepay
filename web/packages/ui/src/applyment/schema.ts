import type { Tone } from '../format/status';
import type { ApplyBankValue, ApplyField, ApplyFormSchema, ApplyInfo, ApplyPeriodValue, ApplyRegionValue } from './types';

/** 进件状态（下标即状态值）。 */
export const APPLY_STATUS: { value: number; label: string; tone: Tone }[] = [
  { value: 0, label: '草稿', tone: 'neutral' },
  { value: 1, label: '审核中', tone: 'info' },
  { value: 2, label: '待账户验证', tone: 'warning' },
  { value: 3, label: '待签约', tone: 'warning' },
  { value: 4, label: '已完成', tone: 'success' },
  { value: 5, label: '已驳回', tone: 'danger' },
  { value: 6, label: '已取消', tone: 'neutral' },
  { value: 7, label: '已冻结', tone: 'danger' },
];

export const applyStatusTone = (s: number): Tone => APPLY_STATUS[s]?.tone ?? 'neutral';
export const applyStatusLabel = (s: number): string => APPLY_STATUS[s]?.label ?? String(s);

/** 可以编辑表单、重新提交的状态：草稿、已驳回。 */
export const applyEditable = (status: number, submitting: boolean): boolean => !submitting && (status === 0 || status === 5);

/** 可以向上游查询进度的状态：审核中、待账户验证、待签约，或提交结果确认中。 */
export const applyQueryable = (status: number, submitting: boolean): boolean => submitting || status === 1 || status === 2 || status === 3;

/** 管控记录状态：0 处理中 1 已解除。 */
export const RISK_STATUS: { value: number; label: string; tone: Tone }[] = [
  { value: 0, label: '处理中', tone: 'warning' },
  { value: 1, label: '已解除', tone: 'success' },
];

/** 不产生值的展示型字段。 */
export const isDecor = (f: ApplyField): boolean => f.type === 'title' || f.type === 'tips';

/** 单个文件 ≤ 5 MiB，只允许 jpg/jpeg/png/bmp/pdf（后端按内容再判断一次）。 */
export const APPLY_FILE_MAX = 5 * 1024 * 1024;
export const APPLY_IMAGE_EXT = ['jpg', 'jpeg', 'png', 'bmp'];
export const APPLY_FILE_EXT = [...APPLY_IMAGE_EXT, 'pdf'];
export const LONG_TERM = '长期';

/** 前端预检：返回错误文案；通过返回 undefined。 */
export function checkUploadFile(file: File, kind: 'image' | 'file'): string | undefined {
  const ext = file.name.split('.').pop()?.toLowerCase() ?? '';
  const allowed = kind === 'image' ? APPLY_IMAGE_EXT : APPLY_FILE_EXT;
  if (!allowed.includes(ext)) return `「${file.name}」格式不支持，仅支持 ${allowed.join(' / ')}`;
  if (file.size > APPLY_FILE_MAX) return `「${file.name}」超过 5 MB`;
  if (file.size === 0) return `「${file.name}」是空文件`;
  return undefined;
}

/** 全部字段（按步骤顺序展开）。 */
export function allFields(schema: ApplyFormSchema | null | undefined): ApplyField[] {
  return (schema?.steps ?? []).flatMap((s) => s.fields ?? []);
}

/** show_if 比较用的字符串形式：字符串原样；数组取各元素；bank 等对象取 value。 */
function refValues(v: unknown): string[] {
  if (v === null || v === undefined) return [];
  if (Array.isArray(v)) return v.flatMap(refValues);
  if (typeof v === 'object') {
    const o = v as { value?: unknown };
    return typeof o.value === 'string' || typeof o.value === 'number' ? [String(o.value)] : [];
  }
  return [String(v)];
}

/**
 * 字段当前是否显示：show_if 引用的字段值命中 values 才显示；被引用的字段本身隐藏时也隐藏（链式依赖）。
 * `byKey` 为全部字段的索引（跨步骤引用也可以）。
 */
export function fieldVisible(f: ApplyField, info: ApplyInfo, byKey: Map<string, ApplyField>, depth = 0): boolean {
  const cond = f.show_if;
  if (!cond || !cond.field) return true;
  if (depth > 8) return true;
  const ref = byKey.get(cond.field);
  if (ref && !fieldVisible(ref, info, byKey, depth + 1)) return false;
  const vals = refValues(info[cond.field]);
  return vals.some((v) => (cond.values ?? []).includes(v));
}

export function indexFields(schema: ApplyFormSchema | null | undefined): Map<string, ApplyField> {
  return new Map(allFields(schema).map((f) => [f.key, f]));
}

/** 值是否为空（必填校验用）。 */
export function isEmptyValue(f: ApplyField, v: unknown): boolean {
  if (v === null || v === undefined) return true;
  switch (f.type) {
    case 'checkbox':
    case 'images':
      return !Array.isArray(v) || v.length === 0;
    case 'bank':
    case 'branch':
      return typeof v !== 'object' || !(v as ApplyBankValue).value;
    case 'region': {
      const r = v as ApplyRegionValue;
      return !Array.isArray(r.codes) || r.codes.length === 0;
    }
    case 'idcard_valid_period': {
      const p = v as ApplyPeriodValue;
      return !p.begin && !p.end;
    }
    default:
      return typeof v === 'string' ? v.trim() === '' : false;
  }
}

const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

function compileRe(src: string): RegExp | null {
  try {
    return new RegExp(src, 'u');
  } catch {
    try {
      return new RegExp(src);
    } catch {
      return null;
    }
  }
}

/**
 * 校验一个字段：`required` 为假时跳过必填（保存草稿只查格式）。
 * `untouchedMask` 为真表示敏感字段仍是后端给的掩码（不修改），此时不做格式校验。
 */
export function validateField(f: ApplyField, v: unknown, required: boolean, untouchedMask: boolean): string | undefined {
  if (isDecor(f)) return undefined;
  const empty = isEmptyValue(f, v);
  if (empty) return required && f.required ? (['select', 'radio', 'checkbox', 'bank', 'branch', 'region', 'date'].includes(f.type) ? `请选择${f.label}` : ['image', 'images', 'file'].includes(f.type) ? `请上传${f.label}` : `请填写${f.label}`) : undefined;
  if (untouchedMask) return undefined;
  switch (f.type) {
    case 'text':
    case 'textarea':
    case 'number': {
      const s = String(v);
      if (f.max_len && [...s].length > f.max_len) return `${f.label}最多 ${f.max_len} 个字符`;
      if (f.type === 'number' && !/^-?\d+(\.\d+)?$/.test(s.trim())) return `${f.label}必须是数字`;
      if (f.pattern) {
        const re = compileRe(f.pattern);
        if (re && !re.test(s)) return f.pattern_msg || `${f.label}格式不正确`;
      }
      return undefined;
    }
    case 'date':
      return DATE_RE.test(String(v)) ? undefined : `${f.label}格式应为 YYYY-MM-DD`;
    case 'region': {
      const r = v as ApplyRegionValue;
      const need = f.levels && f.levels > 0 ? f.levels : 3;
      return r.codes.length < need ? `请把${f.label}选到最后一级` : undefined;
    }
    case 'idcard_valid_period': {
      const p = v as ApplyPeriodValue;
      if (!p.begin || !DATE_RE.test(p.begin)) return `请选择${f.label}的开始日期`;
      if (!p.end) return `请选择${f.label}的结束日期，或勾选「长期」`;
      if (p.end !== LONG_TERM && (!DATE_RE.test(p.end) || p.end <= p.begin)) return `${f.label}的结束日期必须晚于开始日期`;
      return undefined;
    }
    case 'images': {
      const n = Array.isArray(v) ? v.length : 0;
      return f.max_count && n > f.max_count ? `${f.label}最多 ${f.max_count} 张` : undefined;
    }
    default:
      return undefined;
  }
}

/** 新建时的初始值：后端 info 优先，缺省时取字段 default。 */
export function initialInfo(schema: ApplyFormSchema | null | undefined, info: ApplyInfo | null | undefined): ApplyInfo {
  const out: ApplyInfo = { ...(info ?? {}) };
  for (const f of allFields(schema)) {
    if (isDecor(f) || out[f.key] !== undefined || f.default === undefined || f.default === null) continue;
    out[f.key] = f.default;
  }
  return out;
}

/** 提交用的 info：只保留当前显示、有值的字段（隐藏字段不提交）；文本去掉首尾空白。 */
export function collectInfo(schema: ApplyFormSchema, info: ApplyInfo): ApplyInfo {
  const byKey = indexFields(schema);
  const out: ApplyInfo = {};
  for (const f of byKey.values()) {
    if (isDecor(f) || !fieldVisible(f, info, byKey)) continue;
    const v = info[f.key];
    if (v === undefined || v === null) continue;
    if (typeof v === 'string' && f.type !== 'textarea') {
      const t = v.trim();
      if (t !== '') out[f.key] = t;
      continue;
    }
    if (isEmptyValue(f, v)) continue;
    out[f.key] = v;
  }
  return out;
}

/** 只读展示：把字段值转成文字（图片 / 文件由调用方单独渲染）。 */
export function displayValue(f: ApplyField, v: unknown): string {
  if (v === null || v === undefined || v === '') return '-';
  const optLabel = (x: string) => f.options?.find((o) => o.value === x)?.label ?? x;
  switch (f.type) {
    case 'select':
    case 'radio':
      return optLabel(String(v));
    case 'checkbox':
      return Array.isArray(v) && v.length ? v.map((x) => optLabel(String(x))).join('、') : '-';
    case 'bank':
    case 'branch': {
      const b = v as ApplyBankValue;
      return b.label || b.value || '-';
    }
    case 'region': {
      const r = v as ApplyRegionValue;
      return r.names?.length ? r.names.join(' / ') : (r.codes ?? []).join(' / ') || '-';
    }
    case 'idcard_valid_period': {
      const p = v as ApplyPeriodValue;
      return p.begin || p.end ? `${p.begin || '?'} 至 ${p.end || '?'}` : '-';
    }
    default:
      return typeof v === 'object' ? JSON.stringify(v) : String(v);
  }
}

/** 字段值里的文件 ID 列表（image / images / file）。 */
export function fileIds(f: ApplyField, v: unknown): string[] {
  if (f.type === 'images') return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string' && x !== '') : [];
  if (f.type === 'image' || f.type === 'file') return typeof v === 'string' && v ? [v] : [];
  return [];
}

/** 两个值是否相同（依赖字段变化时清空下游用）。 */
export const sameValue = (a: unknown, b: unknown): boolean => JSON.stringify(a ?? null) === JSON.stringify(b ?? null);
