import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// For development, start "homegrown ui --port 7480" and open the address of
// Vite with the same text after the #. API can name another server.
export default defineConfig({
  plugins: [react()],
  // The content security policy forbids inline files.
  build: { assetsInlineLimit: 0, license: { fileName: 'licenses.md' } },
  server: { proxy: { '/api': { target: process.env.API ?? 'http://127.0.0.1:7480', secure: false } } },
})
