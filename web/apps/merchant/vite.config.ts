import { merchantMock } from '../../mock/merchant.ts';
import { appConfig } from '../../vite.shared.ts';

// 商户中心：base /merchant/，API /merchant/api，构建到 internal/webui/dist/merchant
export default appConfig({ name: 'merchant', root: import.meta.dirname, port: 8197, mock: merchantMock });
