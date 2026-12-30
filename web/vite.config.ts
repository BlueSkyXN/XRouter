import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig(({ mode }) => ({
  plugins: [react()],
  base: mode === 'console' ? '/console/' : '/',
  define: { __CONSOLE__: JSON.stringify(mode === 'console') },
  build: { outDir: mode === 'console' ? 'console/dist' : '../platform/ui', emptyOutDir: true },
  server: { proxy: { '/api': 'http://127.0.0.1:8090', '/console/api': 'http://127.0.0.1:8081' } },
}));
