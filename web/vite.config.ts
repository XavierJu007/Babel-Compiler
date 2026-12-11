import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';

const proxyTarget = 'http://127.0.0.1:8080';

export default defineConfig({
  base: '/ui/',
  plugins: [react(), tailwindcss()],
  server: {
    proxy: {
      '/api': proxyTarget,
      '/v1': proxyTarget,
      '/v1beta': proxyTarget,
      '/healthz': proxyTarget,
      '/assets': proxyTarget,
    },
  },
  build: {
    outDir: '../babel-go/ui/dist',
    emptyOutDir: true,
    rollupOptions: {
      output: {
        manualChunks: {
          three: ['three', '@react-three/fiber', '@react-three/drei'],
          motion: ['motion'],
        },
      },
    },
  },
});
