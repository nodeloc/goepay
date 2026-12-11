import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { useEffect, useRef, useState, type ChangeEvent } from 'react';
import { errorMessage } from '../api/client';
import { useApi } from '../api/query';
import { cx } from '../cx';
import { Button, IconButton } from '../components/Button';
import { useFieldControl } from '../components/Field';
import { Input, SearchInput } from '../components/Input';
import { Popover } from '../components/Popover';
import { Select } from '../components/Select';
import { Spinner } from '../components/Display';
import { toast } from '../components/Toast';
import { Checkbox } from '../components/Toggles';
import { Icon } from '../icons/Icon';
import { APPLY_FILE_EXT, APPLY_IMAGE_EXT, LONG_TERM, checkUploadFile } from './schema';
import type { ApplyBankValue, ApplyOption, ApplyPeriodValue, ApplyRegionValue, ApplyUploadResult } from './types';

/** 已上传文件的地址（同源 GET，带 Cookie 鉴权）。 */
export function useApplyFileUrl(): (id: string) => string {
  const api = useApi();
  return (id: string) => api.url(`/applyments/files/${encodeURIComponent(id)}`);
}

// ---------- 多选 ----------

export function CheckboxGroup({ options, value, onChange, disabled, label }: { options: ApplyOption[]; value: string[]; onChange: (v: string[]) => void; disabled?: boolean; label: string }) {
  return (
    <div className="gp-af-checks" role="group" aria-label={label}>
      {options.map((o) => (
        <Checkbox
          key={o.value}
          label={o.label}
          disabled={disabled}
          checked={value.includes(o.value)}
          onCheckedChange={(on) => onChange(on ? [...value.filter((x) => x !== o.value), o.value] : value.filter((x) => x !== o.value))}
        />
      ))}
    </div>
  );
}

// ---------- 图片 / 文件上传 ----------

export interface UploadFieldProps {
  /** image：单张图片；images：多张图片；file：单个文件（图片或 PDF） */
  type: 'image' | 'images' | 'file';
  label: string;
  value: string | string[] | undefined;
  onChange: (v: string | string[] | undefined) => void;
  channelId: number;
  /** 后台代商户上传时必须带上 */
  merchantId?: number;
  maxCount?: number;
  disabled?: boolean;
}

/** 选文件后立即上传到 `/applyments/upload`，值存返回的文件 ID。 */
export function UploadField({ type, label, value, onChange, channelId, merchantId, maxCount, disabled }: UploadFieldProps) {
  const api = useApi();
  const fileUrl = useApplyFileUrl();
  const inputRef = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(0);
  const [names, setNames] = useState<Record<string, string>>({});
  const multi = type === 'images';
  const kind = type === 'file' ? 'file' : 'image';
  const ids = multi ? (Array.isArray(value) ? value : []) : typeof value === 'string' && value ? [value] : [];
  const limit = multi ? Math.max(1, maxCount ?? 9) : 1;
  const full = ids.length >= limit;
  const latest = useRef(ids);
  useEffect(() => {
    latest.current = ids;
  });

  const upload = async (file: File): Promise<string | undefined> => {
    const bad = checkUploadFile(file, kind);
    if (bad) {
      toast.error(bad);
      return undefined;
    }
    const fd = new FormData();
    fd.append('file', file);
    fd.append('apply_channel_id', String(channelId));
    fd.append('kind', kind);
    if (merchantId) fd.append('merchant_id', String(merchantId));
    try {
      const r = await api.post<ApplyUploadResult>('/applyments/upload', fd);
      setNames((n) => ({ ...n, [r.id]: r.name || file.name }));
      return r.id;
    } catch (err) {
      toast.error(`「${file.name}」上传失败：${errorMessage(err)}`);
      return undefined;
    }
  };

  const onPick = async (e: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(e.target.files ?? []);
    e.target.value = '';
    if (!files.length) return;
    const room = multi ? limit - ids.length : 1;
    if (files.length > room) toast.error(`${label}最多 ${limit} 张，多出的文件已忽略`);
    const pick = files.slice(0, Math.max(0, room));
    setUploading((n) => n + pick.length);
    for (const f of pick) {
      const id = await upload(f);
      setUploading((n) => n - 1);
      if (!id) continue;
      if (multi) onChange([...latest.current, id]);
      else onChange(id);
    }
  };

  const remove = (id: string) => {
    if (multi) onChange(ids.filter((x) => x !== id));
    else onChange(undefined);
  };

  const accept = (kind === 'image' ? APPLY_IMAGE_EXT : APPLY_FILE_EXT).map((x) => `.${x}`).join(',');
  return (
    <div className="gp-af-upload">
      <div className="gp-af-files">
        {ids.map((id) =>
          kind === 'image' ? (
            <div key={id} className="gp-af-thumb">
              <a href={fileUrl(id)} target="_blank" rel="noopener noreferrer" title="查看原图">
                <img src={fileUrl(id)} alt={label} loading="lazy" />
              </a>
              {!disabled && <IconButton icon="close" label={`删除${label}`} size="sm" variant="ghost" className="gp-af-thumb-del" onClick={() => remove(id)} />}
            </div>
          ) : (
            <div key={id} className="gp-af-file">
              <Icon name="file" />
              <a href={fileUrl(id)} target="_blank" rel="noopener noreferrer">
                {names[id] ?? '查看已上传的文件'}
              </a>
              {!disabled && <IconButton icon="close" label={`删除${label}`} size="sm" variant="ghost" onClick={() => remove(id)} />}
            </div>
          ),
        )}
        {!full && !disabled && (
          <button type="button" className={cx('gp-af-add', kind === 'file' && 'gp-af-add--file')} onClick={() => inputRef.current?.click()} disabled={uploading > 0}>
            {uploading > 0 ? <Spinner label="上传中" /> : <Icon name="upload" />}
            <span>{uploading > 0 ? '上传中…' : ids.length && !multi ? '重新上传' : '上传'}</span>
          </button>
        )}
        {ids.length === 0 && disabled && <span className="gp-af-muted">未上传</span>}
      </div>
      <input ref={inputRef} type="file" hidden accept={accept} multiple={multi} onChange={(e) => void onPick(e)} />
      <span className="gp-af-muted">
        {kind === 'image' ? '支持 jpg / png / bmp' : '支持 jpg / png / bmp / pdf'}，单个不超过 5 MB{multi ? `，最多 ${limit} 张` : ''}
      </span>
    </div>
  );
}

// ---------- 远程搜索下拉（银行 / 支行） ----------

interface RemotePage {
  items: ApplyBankValue[] | null;
  more?: boolean;
}

export interface RemoteSelectProps {
  /** 接口路径：`/applyments/banks` 或 `/applyments/branches` */
  path: string;
  /** 除 keyword / page 外的查询参数 */
  params: Record<string, string | number | undefined>;
  value: ApplyBankValue | undefined;
  onChange: (v: ApplyBankValue | undefined) => void;
  placeholder?: string;
  disabled?: boolean;
  /** 不可用时触发器上显示的提示（如「请先选择开户银行」） */
  blockedText?: string;
  label: string;
}

/** 可搜索、可翻页的下拉单选；值保存接口返回的整项 `{value,label,extra}`。 */
export function RemoteSelect({ path, params, value, onChange, placeholder = '请选择', disabled, blockedText, label }: RemoteSelectProps) {
  const api = useApi();
  const field = useFieldControl();
  const btnRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const [kw, setKw] = useState('');
  const [q, setQ] = useState('');
  useEffect(() => {
    const t = setTimeout(() => setQ(kw.trim()), 300);
    return () => clearTimeout(t);
  }, [kw]);

  const query = useInfiniteQuery({
    queryKey: [api.base, path, { ...params, keyword: q }],
    queryFn: ({ pageParam, signal }) => api.get<RemotePage>(path, { ...params, keyword: q, page: pageParam }, { signal }),
    initialPageParam: 1,
    getNextPageParam: (last: RemotePage, pages: RemotePage[]) => (last.more ? pages.length + 1 : undefined),
    enabled: open && !disabled,
    staleTime: 5 * 60_000,
  });
  const items = (query.data?.pages ?? []).flatMap((p) => p.items ?? []);
  const blocked = disabled && blockedText;

  return (
    <div className="pa-select">
      <button
        ref={btnRef}
        type="button"
        id={field.id}
        className="pa-select-trigger"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-describedby={field['aria-describedby']}
        aria-invalid={field.invalid || undefined}
        aria-label={label}
        disabled={disabled}
        onClick={() => setOpen((o) => !o)}
      >
        <span className={cx('gp-select-value', !value?.value && 'gp-select-value--placeholder')}>{blocked ? blockedText : value?.value ? value.label || value.value : placeholder}</span>
        <Icon name="chevron-down" />
      </button>
      <Popover open={open} onClose={() => setOpen(false)} anchorRef={btnRef} matchWidth className="gp-af-remote">
        <div className="pa-menu">
          <div className="gp-af-remote-search">
            <SearchInput value={kw} onValueChange={setKw} placeholder="输入关键字搜索" aria-label={`搜索${label}`} data-autofocus />
          </div>
          <div className="gp-af-remote-list" role="listbox" aria-label={label}>
            {items.map((o) => (
              <button
                key={o.value}
                type="button"
                role="option"
                aria-selected={o.value === value?.value}
                className="pa-menu-item"
                onClick={() => {
                  setOpen(false);
                  if (o.value !== value?.value) onChange(o);
                }}
              >
                <span className="gp-select-value">{o.label}</span>
                {o.value === value?.value && <Icon name="check" className="pa-option-check" />}
              </button>
            ))}
            {query.isFetching && (
              <div className="pa-menu-label">
                <Spinner label="加载中" />
              </div>
            )}
            {query.isError && <div className="pa-menu-label gp-af-error">{errorMessage(query.error)}</div>}
            {!query.isFetching && !query.isError && items.length === 0 && <div className="pa-menu-label">没有匹配的结果</div>}
            {query.hasNextPage && !query.isFetchingNextPage && (
              <Button size="sm" variant="text" onClick={() => void query.fetchNextPage()}>
                加载更多
              </Button>
            )}
          </div>
        </div>
      </Popover>
    </div>
  );
}

// ---------- 省市区 ----------

function RegionLevel({ channelId, parent, enabled, value, fallback, onChange, disabled, label }: { channelId: number; parent: string; enabled: boolean; value: string; fallback?: string; onChange: (v: ApplyOption) => void; disabled?: boolean; label: string }) {
  const api = useApi();
  const path = '/applyments/regions';
  const params = { apply_channel_id: channelId, parent };
  const q = useQuery({
    queryKey: [api.base, path, params],
    queryFn: ({ signal }) => api.get<{ items: ApplyOption[] | null }>(path, params, { signal }),
    enabled,
    staleTime: 30 * 60_000,
  });
  const items = q.data?.items ?? [];
  const options = items.map((o) => ({ value: o.value, label: o.label }));
  // 已保存的值不在当前选项里（尚未加载完）时显示保存的名称
  const placeholder = value && fallback ? fallback : !enabled ? '-' : q.isFetching ? '加载中…' : q.isError ? '加载失败' : label;
  return (
    <Select
      aria-label={label}
      value={value || undefined}
      options={options}
      placeholder={placeholder}
      disabled={disabled || !enabled}
      onChange={(v) => {
        const hit = items.find((o) => o.value === v);
        if (hit) onChange(hit);
      }}
    />
  );
}

const LEVEL_NAMES = ['省份', '城市', '区县', '街道'];

/** 省市区级联：逐级调用 `/applyments/regions?parent=`；值 `{codes, names}`。 */
export function RegionField({ channelId, levels, value, onChange, disabled }: { channelId: number; levels?: number; value: ApplyRegionValue | undefined; onChange: (v: ApplyRegionValue | undefined) => void; disabled?: boolean }) {
  const n = Math.min(4, Math.max(1, levels ?? 3));
  const codes = value?.codes ?? [];
  const names = value?.names ?? [];
  const pick = (i: number, o: ApplyOption) => {
    const c = [...codes.slice(0, i), o.value];
    const nm = [...names.slice(0, i), o.label];
    onChange({ codes: c, names: nm });
  };
  return (
    <div className="gp-af-region">
      {Array.from({ length: n }, (_, i) => (
        <RegionLevel
          key={i}
          channelId={channelId}
          parent={i === 0 ? '' : (codes[i - 1] ?? '')}
          enabled={i === 0 || Boolean(codes[i - 1])}
          value={codes[i] ?? ''}
          fallback={names[i]}
          onChange={(o) => pick(i, o)}
          disabled={disabled}
          label={`请选择${LEVEL_NAMES[i]}`}
        />
      ))}
    </div>
  );
}

// ---------- 证件有效期 ----------

export function PeriodField({ value, onChange, disabled, label }: { value: ApplyPeriodValue | undefined; onChange: (v: ApplyPeriodValue) => void; disabled?: boolean; label: string }) {
  const begin = value?.begin ?? '';
  const end = value?.end ?? '';
  const long = end === LONG_TERM;
  return (
    <div className="gp-af-period">
      <Input type="date" aria-label={`${label}开始日期`} value={begin} disabled={disabled} onValueChange={(v) => onChange({ begin: v, end })} wrapClassName="gp-af-date" />
      <span className="gp-af-muted">至</span>
      <Input type="date" aria-label={`${label}结束日期`} value={long ? '' : end} disabled={disabled || long} onValueChange={(v) => onChange({ begin, end: v })} wrapClassName="gp-af-date" />
      <Checkbox label="长期" checked={long} disabled={disabled} onCheckedChange={(on) => onChange({ begin, end: on ? LONG_TERM : '' })} />
    </div>
  );
}
