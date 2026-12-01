# TaskFlow Web UI

基于 React、TypeScript 和 Arco Design 的任务管理前端。使用 React Flow 展示步骤依赖，使用 CodeMirror 编辑 YAML。

## 本地开发

使用 Node.js 22.12 或更新版本。以下命令在 `webui/` 目录执行：

```bash
npm ci
npm run dev
```

Vite 默认监听 <http://localhost:3000>，并将 API 和实时连接转发到 `http://localhost:2376`。代理配置见 `vite.config.ts`。

## 类型检查与生产构建

```bash
npm run typecheck
npm run build
```

`npm run build` 会先运行 TypeScript 类型检查，再将静态资源输出至 `../internal/server/static`。该目录由 Go 后端通过 `go:embed` 嵌入；要让后端二进制包含最新的 Web UI，请先构建前端，再编译 Go 后端。

构建结束时，`vite.config.ts` 里的 `taskflow-gzip-output` 插件会把输出目录中的每个文件压成 `<name>.gz` 并删除原文件，所以该目录里只有 `.gz` 文件。后端（`internal/server/frontend.go`）把它们以压缩形态留在内存：请求带 `Accept-Encoding: gzip` 时原样返回，否则现场解压后返回。这样嵌入体积约从 2.9 MB 降到 0.8 MB。需要注意：

- 不要手工往该目录放未压缩的文件，后端启动时会报错。
- 新增静态文件（例如 `public/` 下的内容）也会被自动压缩，无需额外处理。

## 源码目录

- `src/api/`、`src/types/`：后端接口及类型定义。
- `src/pages/`：任务列表、任务详情、YAML 创建表单和事件页面。
- `src/components/`：共享界面组件、DAG 和编辑器。
- `src/hooks/`、`src/store/`：共享逻辑和应用状态。
