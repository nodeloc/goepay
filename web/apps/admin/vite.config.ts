import { adminMock } from '../../mock/admin.ts';
import { appConfig } from '../../vite.shared.ts';

// 管理后台：base /admin/，API /admin/api，构建到 internal/webui/dist/admin
export default appConfig({ name: 'admin', root: import.meta.dirname, port: 8196, mock: adminMock });
