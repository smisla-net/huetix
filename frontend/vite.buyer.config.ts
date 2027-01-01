import { defineConfig, mergeConfig } from 'vite';
import { fileURLToPath, URL } from 'node:url';
import owner from './vite.config';

// Separate production-only buyer output. It is not copied over stock assets.
export default defineConfig(env => {
  if (env.command !== 'build') throw new Error('Buyer assets are build-only');
  return mergeConfig(owner(env), {
    base: '/checkout/official/assets/ui/',
    build: {
      outDir: 'dist-buyer',
      manifest: false,
      rollupOptions: {
        input: fileURLToPath(new URL('./buyer-checkout.html', import.meta.url)),
      },
    },
  });
});
