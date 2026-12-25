import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vite'

export default defineConfig({
  base: '/ui/',
  plugins: [react(), tailwindcss()],
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  // The Go build embeds this directory with the tag "ui".
  build: { outDir: '../internal/adapter/webui/dist', emptyOutDir: true },
  server: {
    proxy: {
      '/ui/api': process.env.ONEMEM_URL ?? 'http://127.0.0.1:8080',
      '/ui/session': process.env.ONEMEM_URL ?? 'http://127.0.0.1:8080',
    },
  },
})
