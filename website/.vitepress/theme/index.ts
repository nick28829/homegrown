import type { Theme } from 'vitepress'
import Default from 'vitepress/theme-without-fonts'
import Home from './Home.vue'
import './style.css'

export default {
  extends: Default,
  enhanceApp({ app }) { app.component('Home', Home) },
} satisfies Theme
