/**
 * 进件（商户入网申请）的数据形状：管理后台与商户中心共用（接口路径两端相同，商户端少几个字段）。
 * 字段名与后端一致（snake_case）；金额为「元」字符串，时间为 RFC 3339。
 */

/** 下拉 / 单选 / 多选的选项。 */
export interface ApplyOption {
  value: string;
  label: string;
}

/** 动态表单的字段类型。 */
export type ApplyFieldType =
  | 'text'
  | 'textarea'
  | 'number'
  | 'date'
  | 'select'
  | 'radio'
  | 'checkbox'
  | 'image'
  | 'images'
  | 'file'
  | 'bank'
  | 'branch'
  | 'region'
  | 'idcard_valid_period'
  | 'title'
  | 'tips';

/** 动态表单字段（插件给出）。 */
export interface ApplyField {
  /** 值在 info 里的键（title / tips 也会带一个唯一 key） */
  key: string;
  label: string;
  type: ApplyFieldType | string;
  required?: boolean;
  placeholder?: string;
  /** 字段下方的说明 */
  note?: string;
  options?: ApplyOption[] | null;
  /** 文本最大字符数 */
  max_len?: number;
  /** 正则（JS 与 Go RE2 通用） */
  pattern?: string;
  pattern_msg?: string;
  /** 敏感字段：详情 / 编辑时给掩码，原样提交掩码表示不修改 */
  sensitive?: boolean;
  /** 当 field 的值（字符串，或数组中任一元素）在 values 中时才显示 */
  show_if?: { field: string; values: string[] } | null;
  /** images：最多张数 */
  max_count?: number;
  /** region：级数（2 = 省市，3 = 省市区） */
  levels?: number;
  /** branch：依赖的 bank 字段 */
  bank_field?: string;
  /** branch：依赖的 region 字段（取最后一级 code 作为 city） */
  region_field?: string;
  /** bank：按该字段的值过滤银行列表（作为 account_type 查询参数） */
  account_type_field?: string;
  /** 新建时的默认值 */
  default?: unknown;
  readonly?: boolean;
}

export interface ApplyStep {
  title: string;
  note?: string;
  fields: ApplyField[];
}

/** 插件给出的表单结构。 */
export interface ApplyFormSchema {
  steps: ApplyStep[];
}

/** 表单值：键为字段 key，值的形状见 ApplyField.type。 */
export type ApplyInfo = Record<string, unknown>;

/** bank / branch 字段的值（banks / branches 接口返回的项原样保存）。 */
export interface ApplyBankValue {
  value: string;
  label: string;
  extra?: unknown;
}

/** region 字段的值。 */
export interface ApplyRegionValue {
  codes: string[];
  names: string[];
}

/** idcard_valid_period 字段的值；end 为 `YYYY-MM-DD` 或「长期」。 */
export interface ApplyPeriodValue {
  begin: string;
  end: string;
}

/** 上传接口的返回。 */
export interface ApplyUploadResult {
  id: string;
  name: string;
  mime: string;
  size: number;
}

/** 进件渠道摘要（`GET /applyments/form` 的 apply_channel、商户端 `GET /applyments/channels` 的项）。 */
export interface ApplyChannelBrief {
  id: number;
  name: string;
  description?: string;
  price?: string;
  plugin?: string;
  plugin_title?: string;
  mch_types?: ApplyOption[] | null;
}

/** `GET /applyments/form` 的返回。 */
export interface ApplyFormData {
  apply_channel: ApplyChannelBrief;
  mch_types: ApplyOption[] | null;
  mch_type: string;
  form: ApplyFormSchema;
  info: ApplyInfo | null;
  price: string;
  paid: boolean;
}

/** 驳回明细。 */
export interface ApplyAuditDetail {
  field?: string;
  field_name?: string;
  reject_reason?: string;
}

export interface ApplymentExt {
  audit_detail?: ApplyAuditDetail[] | null;
  /** 待账户验证时的打款验证信息（插件定义，按键值展示） */
  account_validation?: Record<string, unknown> | null;
  legal_validation_url?: string;
  [k: string]: unknown;
}

/**
 * 进件状态：0 草稿 1 审核中 2 待账户验证 3 待签约 4 已完成 5 已驳回 6 已取消 7 已冻结。
 * `submitting` 为真表示已提交上游、结果确认中（不能再次提交）。
 */
export interface Applyment {
  id: number;
  apply_no: string;
  apply_channel_id: number;
  apply_channel_name: string;
  plugin: string;
  merchant_id: number;
  /** 仅后台 */
  merchant_name?: string;
  mch_type: string;
  mch_type_text: string;
  mch_name: string;
  third_id: string;
  sub_mchid: string;
  status: number;
  status_text: string;
  submitting: boolean;
  paid: boolean;
  price: string;
  reason: string;
  /** 仅后台 */
  remark?: string;
  sign_url: string;
  sub_channel_id: number | null;
  pay_enabled: boolean | null;
  ext: ApplymentExt | null;
  refresh_at: string | null;
  created_at: string;
  updated_at: string;
}

/** 插件操作按钮：link 直接打开 url；action 调 `POST /applyments/{id}/op`。 */
export interface ApplyOperation {
  key: string;
  label: string;
  type: 'link' | 'action' | string;
  url?: string;
  confirm?: string;
}

/** 敏感操作的确认框内容。 */
export interface ApplyConfirm {
  title: string;
  content: string;
  confirmText: string;
  tone?: 'primary' | 'danger';
}

/**
 * 需要在请求体里带登录密码的一端（商户中心）提供的确认方式：弹窗收集密码，把要并入请求体的字段交给 `send`。
 * 返回 false 表示用户取消；密码不对时由弹窗自己提示并允许重输，其余错误原样抛出。
 * 管理后台不需要传：它的请求客户端会在后端要求二次验证时自动弹窗重发。
 */
export type ApplyAuthorize = (ask: ApplyConfirm, send: (extra: Record<string, unknown>) => Promise<void>) => Promise<boolean>;

/** `GET /applyments/{id}` 的返回。 */
export interface ApplymentDetail {
  applyment: Applyment;
  form: ApplyFormSchema | null;
  info: ApplyInfo | null;
  operations: ApplyOperation[] | null;
}

/** 商户管控记录（status：0 处理中 1 已解除）。 */
export interface MchRisk {
  id: number;
  channel_id: number;
  /** 仅后台 */
  channel_name?: string;
  merchant_id: number;
  /** 仅后台 */
  merchant_name?: string;
  sub_mchid: string;
  mch_name: string;
  third_id: string;
  risk_type: string;
  risk_desc: string;
  punish_type: string;
  punish_desc: string;
  punish_at: string | null;
  recover_way: string;
  recover_url: string;
  status: number;
  status_text: string;
  created_at: string;
  updated_at: string;
}
