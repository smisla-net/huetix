import { defineConfig } from 'vite';
import { browserNotices, publicSourceLinks } from './vendor/browser-notices.mjs';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';
import { fileURLToPath, URL } from 'node:url';

export default defineConfig(env => {
  const links = publicSourceLinks(process.env, env);
  return {
    define: {'import.meta.env.HUETIX_PUBLIC_SOURCE': JSON.stringify(links)},
    base: '/owner-cookie-assets/',
    publicDir: false,
    plugins: [react(), tailwindcss()],
    resolve: {alias: {
      '@/registry/default': fileURLToPath(new URL('./src/registry', import.meta.url)),
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    }},
    server: {host: '127.0.0.1', port: 4173, strictPort: true},
    build: {
      target: 'es2022',
      assetsInlineLimit: 0,
      rollupOptions: {
        input: fileURLToPath(new URL('./owner-cookie.html', import.meta.url)),
        output: {
          banner: chunk => chunk.isEntry ? browserNotices(links) : '',
          entryFileNames: 'assets/[name]-[hash].js',
          chunkFileNames: 'assets/[name]-[hash].js',
          assetFileNames: 'assets/[name]-[hash][extname]',
        },
      },
    },
  };
});
