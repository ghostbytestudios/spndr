import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'node',
    env: { VITE_SPNDR_DEMO: 'true' },
    include: ['src/**/*.test.{ts,tsx}'],
  },
});
