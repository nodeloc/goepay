import type { ApplyOption } from '@goepay/ui';
import type { PluginInput } from '../../lib/types';

/** 进件插件（`GET /applyment-plugins`）。inputs 与通道插件参数同形。 */
export interface ApplyPlugin {
  name: string;
  title: string;
  inputs: PluginInput[] | null;
  /** 可关联的支付通道插件名 */
  channel_plugins: string[] | null;
  note?: string;
  mch_types: ApplyOption[] | null;
}

/** 进件渠道（status：0 停用 1 启用）。 */
export interface ApplyChannel {
  id: number;
  plugin: string;
  plugin_title: string;
  channel_id: number;
  channel_name: string;
  name: string;
  description: string;
  price: string;
  sort: number;
  /** 可见的商户组；空 = 全部 */
  group_ids: number[] | null;
  status: number;
  created_at: string;
  updated_at: string;
}

/** `GET /apply-channels/{id}`。 */
export interface ApplyChannelDetail {
  apply_channel: ApplyChannel;
  inputs: PluginInput[] | null;
  config: Record<string, string> | null;
  config_masked: Record<string, string> | null;
  config_set: Record<string, boolean> | null;
  actions: { key: string; label: string; confirm?: string }[] | null;
}
