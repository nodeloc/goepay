# design/ —— UI 设计稿

这个目录保存管理后台与品牌标识的**设计稿**，是设计工具（画布式设计工具）导出的源文件，用来记录界面与视觉规范的来源。**它不是构建产物，也不参与构建**：Go 编译、`pnpm build`、Docker 镜像都不会读取这里的文件（`.dockerignore` 也把它排除在构建上下文之外），删除或修改它们不影响程序运行。

| 路径 | 内容 |
| --- | --- |
| `admin/*.dc.html` | 管理后台各页面的设计稿（仪表盘、登录、订单、订单详情、商户、结算、通道、投诉、统计、设置等），每个文件是画布上的一块画板 |
| `admin/canvas.json` | 画布描述：画板的位置、尺寸与标题 |
| `admin/ds/payadmin/` | 设计系统：`tokens.json`（设计令牌）及由它生成的 `tokens.css`、组件样式 `components/bundle.css` |
| `logo/*.dc.html`、`logo/canvas.json` | 品牌标识：标志、字标、配色、应用图标、尺寸规范 |

## 与前端代码的关系

- 前端的设计令牌与组件样式是从 `admin/ds/payadmin/` **拷贝**到 `web/packages/ui/src/styles/` 的（见该目录 `index.css` 的注释），前端只认 `web/` 里的副本。修改样式时以 `web/` 为准；需要同步设计系统时，再手工把改动带回这里或从这里重新拷贝。
- 标志与字标在前端的实现见 `web/packages/ui/src/logo/`。
- 设计稿里的商户名、金额、单号、邮箱等都是虚构的示例数据（邮箱使用 `example.com`）。

## 查看

`.dc.html` 依赖设计工具运行时提供的脚本（文件中引用的 `support.js` 不在仓库里），用浏览器直接打开只能看到未经排版的静态内容；请在支持该格式的设计工具中打开 `canvas.json` 所在目录查看。想看实际界面，直接运行程序（见 [README](../README.md#快速开始)）或在 `web/` 下执行 `pnpm mock:admin`，不需要后端。
