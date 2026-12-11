import { Button, Card, Empty, FormField, Modal, Money, RadioGroup, Tag, usePageMeta, type ApplyChannelBrief } from '@goepay/ui';
import { useState } from 'react';
import { useNavigate } from 'react-router';
import { Async } from '../../components/Async';
import { useGet } from '../../lib/query';

const T = {
  title: '可用进件渠道',
  crumbs: ['商户进件', '可用进件渠道'],
  intro: '通过进件把你的主体资料提交给上游支付机构开通收款。审核通过（并完成签约）后，平台会自动为你配置对应的收款通道。',
  free: '免费',
  fee: '进件费',
  feeNote: '首次提交时从余额扣除',
  apply: '申请',
  empty: '暂无可用的进件渠道',
  pickTitle: (n: string) => `申请「${n}」`,
  mchType: '主体类型',
  mchTypeHelp: '按营业执照（或证件）上的主体类型选择，提交后如需更换需重新填写资料',
  next: '开始填写',
  cancel: '取消',
  records: '我的进件',
};

/** 可用进件渠道（卡片）：显示价格与说明，「申请」后选择主体类型进入表单。 */
export default function Channels() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const navigate = useNavigate();
  const q = useGet<{ items: ApplyChannelBrief[] | null }>('/applyments/channels');
  const [picking, setPicking] = useState<ApplyChannelBrief | null>(null);
  const [mchType, setMchType] = useState('');

  const go = (c: ApplyChannelBrief, type: string) => navigate(`/applyment/new?channel=${c.id}${type ? `&mch_type=${encodeURIComponent(type)}` : ''}`);
  const apply = (c: ApplyChannelBrief) => {
    const types = c.mch_types ?? [];
    if (types.length <= 1) {
      go(c, types[0]?.value ?? '');
      return;
    }
    setMchType(types[0].value);
    setPicking(c);
  };

  return (
    <>
      <p className="mc-hint">{T.intro}</p>
      <Async query={q}>
        {(d) =>
          (d.items ?? []).length === 0 ? (
            <Card>
              <Empty>{T.empty}</Empty>
            </Card>
          ) : (
            <div className="mc-grid-3">
              {(d.items ?? []).map((c) => (
                <div key={c.id} className="pa-card mc-plan">
                  <div className="mc-plan-head">
                    <strong>{c.name}</strong>
                    {c.plugin_title && (
                      <Tag tone="neutral" plain>
                        {c.plugin_title}
                      </Tag>
                    )}
                  </div>
                  <div className="mc-plan-price">
                    {Number(c.price) > 0 ? (
                      <>
                        <span>{T.fee}</span>
                        <Money value={c.price ?? '0'} />
                        <span>{T.feeNote}</span>
                      </>
                    ) : (
                      <Tag tone="success">{T.free}</Tag>
                    )}
                  </div>
                  {c.description && <p className="mc-plan-desc">{c.description}</p>}
                  {(c.mch_types ?? []).length > 0 && (
                    <div className="mc-plan-desc">
                      {T.mchType}：{(c.mch_types ?? []).map((t) => t.label).join('、')}
                    </div>
                  )}
                  <div className="mc-plan-foot">
                    <Button variant="primary" onClick={() => apply(c)}>
                      {T.apply}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )
        }
      </Async>
      <Modal
        open={picking !== null}
        onClose={() => setPicking(null)}
        title={picking ? T.pickTitle(picking.name) : ''}
        width={480}
        footer={
          <>
            <Button onClick={() => setPicking(null)}>{T.cancel}</Button>
            <Button variant="primary" disabled={!mchType} onClick={() => picking && go(picking, mchType)} data-autofocus>
              {T.next}
            </Button>
          </>
        }
      >
        {picking && (
          <FormField label={T.mchType} required help={T.mchTypeHelp}>
            <RadioGroup aria-label={T.mchType} value={mchType} options={picking.mch_types ?? []} onChange={setMchType} />
          </FormField>
        )}
      </Modal>
    </>
  );
}
