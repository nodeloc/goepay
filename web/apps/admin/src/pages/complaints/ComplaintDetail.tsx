import { Navigate, useParams } from 'react-router';

/** `/complaints/:id`（订单详情、角标等处的深链）→ 投诉处理页并选中该投诉。 */
export default function ComplaintDetail() {
  const { id } = useParams();
  return <Navigate to={id && /^\d+$/.test(id) ? `/complaints?id=${id}` : '/complaints'} replace />;
}
