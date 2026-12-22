import { Alert, ApplyEditor, ApplyExtView, ButtonLink, Card, applyEditable, usePageMeta, type ApplymentDetail } from '@goepay/ui';
import { useNavigate, useParams, useSearchParams } from 'react-router';
import { Async } from '../../components/Async';
import { DetailHead } from '../../components/DetailHead';
import { useSensitive } from '../../components/useSensitive';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  newTitle: '新增进件',
  editTitle: '修改进件资料',
  crumbs: ['商户进件'],
  back: '返回可用进件渠道',
  backDetail: '返回进件详情',
  cancel: '取消',
  noChannel: '缺少进件渠道，请从「可用进件渠道」选择后再申请。',
  notEditable: '只有草稿或被驳回、且不在确认中的申请可以修改资料。',
  newSub: '按步骤填写主体、经营与结算资料；可以随时保存草稿，稍后在「我的进件」里继续填写。',
};

/** 新增进件（/applyment/new?channel=&mch_type=）与修改草稿 / 被驳回的申请（/applyment/records/:id/edit）。 */
export default function Edit() {
  const { id } = useParams();
  const isNew = id === undefined;
  usePageMeta({ title: isNew ? T.newTitle : T.editTitle, crumbs: [...T.crumbs, isNew ? T.newTitle : T.editTitle] });
  if (isNew) return <NewForm />;
  return <EditLoader id={id} />;
}

function NewForm() {
  const [sp] = useSearchParams();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const [authorize, dialog] = useSensitive();
  const channelId = Number(sp.get('channel') ?? '');
  const mchType = sp.get('mch_type') ?? undefined;
  return (
    <>
      {dialog}
      <DetailHead backTo="/applyment/channels" backLabel={T.back} title={T.newTitle} sub={T.newSub} />
      <Card>
        {!channelId ? (
          <Alert tone="warning">{T.noChannel}</Alert>
        ) : (
          <ApplyEditor
            authorize={authorize}
            channelId={channelId}
            mchType={mchType}
            onSaved={(id, submitted) => {
              invalidate('/applyments', '/account');
              // 草稿保存后留在当前页继续填写；提交后进入详情看进度
              if (submitted) navigate(`/applyment/records/${id}`, { replace: true });
            }}
            extraActions={
              <ButtonLink to="/applyment/channels" variant="text">
                {T.cancel}
              </ButtonLink>
            }
          />
        )}
      </Card>
    </>
  );
}

function EditLoader({ id }: { id: string }) {
  const q = useGet<ApplymentDetail>(`/applyments/${id}`, undefined, { staleTime: Infinity });
  return <Async query={q}>{(d) => <EditForm d={d} />}</Async>;
}

function EditForm({ d }: { d: ApplymentDetail }) {
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const [authorize, dialog] = useSensitive();
  const a = d.applyment;
  return (
    <>
      {dialog}
      <DetailHead backTo={`/applyment/records/${a.id}`} backLabel={T.backDetail} title={T.editTitle} sub={`${a.apply_no} · ${a.apply_channel_name}`} />
      <Card>
        {!applyEditable(a.status, a.submitting) ? (
          <Alert tone="warning">{T.notEditable}</Alert>
        ) : (
          <>
            {a.status === 5 && <ApplyExtView a={a} form={d.form} />}
            <ApplyEditor
              authorize={authorize}
              channelId={a.apply_channel_id}
              applymentId={a.id}
              mchType={a.mch_type}
              submitText={a.status === 5 ? '重新提交' : undefined}
              onSaved={(_, submitted) => {
                invalidate('/applyments', '/account');
                if (submitted) navigate(`/applyment/records/${a.id}`, { replace: true });
              }}
              extraActions={
                <ButtonLink to={`/applyment/records/${a.id}`} variant="text">
                  {T.cancel}
                </ButtonLink>
              }
            />
          </>
        )}
      </Card>
    </>
  );
}
