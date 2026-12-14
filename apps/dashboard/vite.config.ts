import { defineConfig, loadEnv } from 'vite'

function assertSafeProxyTarget(target: string): string {
  let url: URL
  try {
    url = new URL(target)
  } catch {
    throw new Error(`Invalid VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET: ${target}`)
  }
  const loopback = url.hostname === '127.0.0.1' || url.hostname === 'localhost' || url.hostname === '::1'
  if (url.protocol === 'http:' && !loopback) {
    throw new Error('VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET must use HTTPS for non-loopback hosts because missed-finding requests carry bearer tokens')
  }
  return target
}

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, __dirname, '')
  const proxyTarget = assertSafeProxyTarget(
    process.env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ?? 'http://127.0.0.1:8080',
  )
  return {
    server: {
      proxy: {
        '/v1/open': {
          target: proxyTarget,
          changeOrigin: true,
        },
        '/v1/missed-findings': {
          target: proxyTarget,
          changeOrigin: true,
        },
      },
    },
  }
})
