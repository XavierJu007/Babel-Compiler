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
    // Keep Three.js and on-demand 3D lattice chunks out of initial HTML modulepreload links!
    modulePreload: {
      resolveDependencies: (_filename, deps) =>
        deps.filter((dep) => !/(^|\/)(three|BabelLatticeScene)[^/]*\.js$/i.test(dep)),
    },
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (id.includes('node_modules/three/') || id.includes('node_modules/@react-three/')) {
            return 'three';
          }
          if (id.includes('node_modules/motion/') || id.includes('node_modules/framer-motion/')) {
            return 'motion';
          }
          if (
            id.includes('node_modules/react/') ||
            id.includes('node_modules/react-dom/') ||
            id.includes('node_modules/scheduler/')
          ) {
            return 'vendor-react';
          }
          if (id.includes('node_modules/lucide-react/')) {
            return 'vendor-icons';
          }
          return undefined;
        },
      },
    },
  },
});
