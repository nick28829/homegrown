import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitepress'

const here = (path: string) => fileURLToPath(new URL(path, import.meta.url))
const repository = 'https://github.com/nick28829/homegrown'

// The list of pages in docs/README.md is also the menu. The part for
// contributors is only for people who read the files in the repository.
const sections = readFileSync(here('../../docs/README.md'), 'utf8').split(/^## /m).slice(1)
const sidebar = sections.filter((s) => !s.startsWith('For contributors')).map((s) => ({
  text: s.split('\n', 1)[0],
  items: [...s.matchAll(/^- \[(.+)\]\((.+)\.md\)$/gm)].map(([, text, page]) => ({ text, link: '/docs/' + page })),
}))
const pages = sidebar.flatMap((s) => s.items.map((i) => i.link.slice(1) + '.md'))

export default defineConfig({
  title: 'Homegrown',
  description: 'Turn cloud VMs, rack servers and Raspberry Pis into one private cloud.',
  lang: 'en',
  // GitHub Pages without an own domain serves the site from a directory.
  base: (process.env.BASE_PATH ?? '') + '/',
  srcDir: '..',
  srcExclude: ['*.md', '{prototypes,test,ui,dist,website/node_modules}/**', 'docs/{PLAN,README}.md'],
  rewrites: { 'website/index.md': 'index.md' },
  outDir: './dist',
  cleanUrls: true,
  head: [
    ['link', { rel: 'icon', href: (process.env.BASE_PATH ?? '') + '/icon.svg' }],
    ['meta', { name: 'theme-color', content: '#1f5b3c' }],
    ['meta', { property: 'og:title', content: 'Homegrown' }],
    ['meta', { property: 'og:description', content: 'Turn cloud VMs, rack servers and Raspberry Pis into one private cloud.' }],
  ],
  vite: {
    publicDir: here('../../ui/public'),
    // The pages are outside of this directory and would not find Vue.
    plugins: [{
      name: 'find-vue',
      enforce: 'pre',
      resolveId(id, importer, options) {
        if (/^vue($|\/)/.test(id) && importer?.includes('/docs/')) return this.resolve(id, here('config.ts'), { ...options, skipSelf: true })
      },
    }],
  },
  // Links to headings must work on GitHub as well.
  markdown: { anchor: { slugify: (s) => s.trim().toLowerCase().replace(/[^\p{L}\p{N}\s_-]/gu, '').replace(/\s/g, '-') } },
  transformPageData(page) {
    if (page.filePath.startsWith('docs/') && !pages.includes(page.filePath)) {
      throw new Error(page.filePath + ' is missing in docs/README.md')
    }
  },
  themeConfig: {
    logo: '/icon.svg',
    nav: [{ text: 'Docs', link: sidebar[0].items[0].link, activeMatch: '^/docs/' }],
    sidebar: { '/docs/': sidebar },
    outline: 'deep',
    search: { provider: 'local' },
    socialLinks: [{ icon: 'github', link: repository }],
    editLink: { pattern: repository + '/edit/main/:path', text: 'Improve this page' },
    footer: { message: `<a href="${repository}/blob/main/LICENSE">Apache 2.0</a> · <a href="${repository}/security/policy">Report a vulnerability</a>` },
  },
})
