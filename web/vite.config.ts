import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// 构建产物输出到 dist/，由 web/embed.go 内嵌进 Go 二进制。
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
  },
  server: {
    port: 5173,
    strictPort: true,
  },
})
