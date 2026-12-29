/**
 * 应用入口
 */

import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { ConfigProvider } from '@arco-design/web-react'
import { setCreateRoot } from '@arco-design/web-react/es/_util/react-dom'
import zhCN from '@arco-design/web-react/es/locale/zh-CN'
import { AuthGate } from './components/layout/AuthGate'
import { initTheme } from './store/theme'
import './styles/index.scss'

// Arco's static Modal and Message APIs need the React 19 client renderer.
setCreateRoot(createRoot)

// 在首次渲染前写入 data-theme 与 arco-theme，避免深浅主题闪跳
initTheme()

const container = document.getElementById('root')
if (!container) {
  throw new Error('未找到挂载点 #root')
}

createRoot(container).render(
  <StrictMode>
    <ConfigProvider locale={zhCN}>
      <AuthGate />
    </ConfigProvider>
  </StrictMode>,
)
