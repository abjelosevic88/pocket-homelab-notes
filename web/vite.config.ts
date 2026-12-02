import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import { fileURLToPath } from 'node:url'
import { readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createHash } from 'node:crypto'

const here = (p: string) => fileURLToPath(new URL(p, import.meta.url))

// The offline helper (sw/sw.js) is written next to the app with the list of files to keep and a
// version that changes with them, so a new build replaces the kept copy.
function offline(): Plugin {
  return {
    name: 'offline',
    apply: 'build',
    // After every file is written (the pages are added last), so the list has them all.
    writeBundle(options, bundle) {
      // Old font formats are left out (every browser that runs this reads .woff2).
      const files = Object.keys(bundle).filter(f => !/\.(map|ttf|woff)$/.test(f)).sort()
      const urls = ['/', '/manifest.webmanifest', '/favicon.svg', '/apple-touch-icon.png', '/icon-192.png',
        ...files.map(f => (f === 'index.html' ? null : `/${f}`)).filter(Boolean)]
      const version = createHash('sha256').update(files.join('\n')).digest('hex').slice(0, 12)
      const src = readFileSync(here('./sw/sw.js'), 'utf8')
        .replace('__VERSION__', version)
        .replace('__PRECACHE__', JSON.stringify(urls))
      writeFileSync(join(options.dir!, 'sw.js'), src)
    },
  }
}

// Two pages: the app, and the note editor (the same Milkdown editor the Pocket
// Homelab app ships), which runs in a frame of the app's page.
export default defineConfig({
  plugins: [react(), offline()],
  resolve: {
    alias: [
      // The editor brings its own short list of languages; the full catalogue is not shipped.
      { find: /^@codemirror\/language-data$/, replacement: here('./src/editor/stubs/language-data.js') },
      // Crepe's own LaTeX feature is off; formulas load KaTeX themselves (math.js).
      { find: /^katex$/, replacement: here('./src/editor/stubs/katex.js') },
    ],
  },
  build: {
    chunkSizeWarningLimit: 4000,
    rollupOptions: {
      input: { main: here('./index.html'), editor: here('./editor.html') },
    },
  },
  server: {
    proxy: { '/api': 'http://localhost:8080', '/index.php': 'http://localhost:8080', '/remote.php': 'http://localhost:8080' },
  },
})
