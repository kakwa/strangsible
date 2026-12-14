import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import istanbul from 'vite-plugin-istanbul'

// https://vite.dev/config/
export default defineConfig({
  plugins: [
    react(),
    // Instrument the bundle only for `make ui-coverage` (VITE_COVERAGE=true).
    // Production builds are left untouched.
    istanbul({
      include: 'src/**/*.{js,jsx}',
      extension: ['.js', '.jsx'],
      requireEnv: true,
      forceBuildInstrument: true,
    }),
  ],
  server: {
    port: 5173,
    proxy: {
      // Proxy API calls to the strangsible server during development.
      '/api': 'http://localhost:8080',
    },
  },
  build: {
    outDir: 'dist',
    // Keep modern CSS syntax (notably light-dark()) intact. The default
    // baseline target predates light-dark() support, and lightningcss then
    // rewrites it into a var(--lightningcss-*) fallback pair that resolves
    // to an invalid value — dropping the whole declaration (e.g. the diff
    // tints in index.css). Chrome 123 / Firefox 120 / Safari 17.5 all ship
    // light-dark() natively.
    cssTarget: 'chrome123',
  },
})
