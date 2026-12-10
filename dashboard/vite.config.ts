import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  build: {
    rollupOptions: {
      input: { main: 'index.html', ab: 'ab.html' },
    },
  },
  // maplibre-gl 6 은 자체 워커 파일을 쓰므로 사전 번들링하면 워커 경로가 깨진다.
  optimizeDeps: { exclude: ['maplibre-gl'] },
  server: {
    // Go 상태 서비스(stated) 프록시
    proxy: { '/api': { target: 'http://localhost:8080', rewrite: (p) => p.replace(/^\/api/, '') } },
  },
});
