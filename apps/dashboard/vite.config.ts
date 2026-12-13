import { defineConfig } from 'vite'

export default defineConfig({
  server: {
    proxy: {
      '/v1/open': {
        target: process.env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? 'http://127.0.0.1:8080',
        changeOrigin: true,
      },
    },
  },
})
