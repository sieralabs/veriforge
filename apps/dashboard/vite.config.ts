import { defineConfig, loadEnv } from 'vite'

function assertSafeProxyTarget(target: string): string {
  let url: URL
  try {
    url = new URL(target)
  } catch {
    throw new Error(`Invalid VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET: ${target}`)
  }
  const hostname = url.hostname.replace(/^\[|\]$/g, '')
  const loopback = hostname === '127.0.0.1' || hostname === 'localhost' || hostname === '::1'
  if (url.protocol !== 'https:' && !(url.protocol === 'http:' && loopback)) {
    throw new Error(
      'VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET must use HTTPS, or HTTP only for a loopback host, because missed-finding requests carry bearer tokens',
    )
  }
  return target
}

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, import.meta.dirname, '')
  const proxyTarget = assertSafeProxyTarget(
    process.env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ??
      env.VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET ??
      'http://127.0.0.1:8080',
  )
  return {
    server: {
      proxy: {
        '/v1/auth': {
          target: proxyTarget,
          changeOrigin: true,
        },
        '/v1/me': {
          target: proxyTarget,
          changeOrigin: true,
        },
        '/v1/open': {
          target: proxyTarget,
          changeOrigin: true,
        },
        '/v1/missed-findings': {
          target: proxyTarget,
          changeOrigin: true,
        },
        '/healthz': {
          target: proxyTarget,
          changeOrigin: true,
        },
      },
    },
    build: {
      chunkSizeWarningLimit: 600,
      rolldownOptions: {
        output: {
          codeSplitting: {
            groups: [
              {
                name: 'three-vendor',
                test: /node_modules[\\/]three[\\/]/,
              },
            ],
          },
        },
      },
    },
  }
})
