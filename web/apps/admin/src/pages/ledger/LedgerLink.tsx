import { ButtonLink, Can } from '@goepay/ui';
import { P } from '../../lib/perms';
import { entriesOf } from './types';

/** 业务详情页头部的「查看凭证」按钮：跳到该业务单号的记账凭证列表（需要 ledger.view）。 */
export function LedgerLink({ bizNo }: { bizNo: string | number | null | undefined }) {
  if (bizNo === null || bizNo === undefined || bizNo === '') return null;
  return (
    <Can perm={P.ledgerView}>
      <ButtonLink to={entriesOf(bizNo)} icon="book">
        查看凭证
      </ButtonLink>
    </Can>
  );
}
