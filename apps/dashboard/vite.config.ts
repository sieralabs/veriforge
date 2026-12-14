import { defineConfig, loadEnv } from 'vite'

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, __dirname, '')
  return {
    server: {
      proxy: {
        '/v1/open': {
          target: process.env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? 'http://127.0.0.1:8080',
          changeOrigin: true,
        },
        '/v1/missed-findings': {
          target: process.env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? 'http://127.0.0.1:8080',
          changeOrigin: true,
        },
      },
    },
  }
})
