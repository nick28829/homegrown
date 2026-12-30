<script setup lang="ts">
// A small model of a garden. It follows the rules of the scheduler and uses
// the words of the program, see internal/garden/survive.go.
import { computed, onUnmounted, ref } from 'vue'

type Server = { name: string; kind: string; on: boolean }
const servers = ref<Server[]>([
  { name: 'server-1', kind: 'Cloud VM', on: true },
  { name: 'server-2', kind: 'Rack server', on: true },
  { name: 'server-3', kind: 'Raspberry Pi', on: true },
])
const copies = ref([
  { app: 'web', at: 0 }, { app: 'web', at: 1 },
  { app: 'api', at: 1 }, { app: 'api', at: 2 },
])
const working = computed(() => servers.value.filter((s) => s.on).length)
const moving = ref(false)
const text = computed(() => {
  if (moving.value) return 'A server is lost. Its containers start on the others.'
  if (working.value === 3) return 'Your garden survives losing any one server.'
  if (working.value === 2) return 'Everything works. Your garden does not survive losing another server until the missing one is back.'
  return 'Too few servers are left to decide. Apps on the last one keep running, but nothing moves until another is back.'
})

let timer: ReturnType<typeof setTimeout> | undefined
onUnmounted(() => clearTimeout(timer))

function toggle(i: number) {
  servers.value[i].on = !servers.value[i].on
  clearTimeout(timer)
  moving.value = !servers.value[i].on && working.value >= 2 && copies.value.some((c) => c.at === i)
  timer = setTimeout(settle, moving.value ? 1400 : 500)
}

function settle() {
  moving.value = false
  if (working.value < 2) return
  const load = (at: number, app?: string) => copies.value.filter((c) => c.at === at && (!app || c.app === app)).length
  const best = (app: string) => servers.value.map((_, i) => i).filter((i) => servers.value[i].on)
    .sort((a, b) => load(a, app) - load(b, app) || load(a) - load(b))[0]
  for (const c of copies.value) {
    if (!servers.value[c.at].on || load(c.at, c.app) > 1) c.at = best(c.app)
  }
}
</script>

<template>
  <figure class="garden">
    <div class="servers">
      <div v-for="(s, i) in servers" :key="s.name" class="server" :class="{ off: !s.on }">
        <p><strong>{{ s.name }}</strong><br />{{ s.kind }}</p>
        <TransitionGroup tag="ul" name="copy" :aria-label="'Containers on ' + s.name">
          <li v-for="(c, n) in copies.map((c, n) => ({ ...c, n })).filter((c) => c.at === i)" :key="c.n" :class="c.app">{{ c.app }}</li>
        </TransitionGroup>
        <button type="button" @click="toggle(i)">{{ s.on ? 'Unplug' : 'Plug in' }}<span class="hidden"> {{ s.name }}</span></button>
      </div>
    </div>
    <figcaption role="status" :class="working === 3 ? 'good' : working === 2 ? 'wait' : 'bad'">{{ text }}</figcaption>
  </figure>
</template>

<style scoped>
.garden { margin: 0; display: grid; gap: 1rem; }
.servers { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: .75rem; }
.server { display: grid; grid-template-rows: auto 1fr auto; gap: .9rem; padding: 1rem; min-height: 15rem; background: var(--vp-c-bg); border: 1px solid var(--vp-c-divider); border-radius: 12px; }
.server p { margin: 0; font-size: .85rem; line-height: 1.45; color: var(--vp-c-text-2); }
.server strong { color: var(--vp-c-text-1); font-size: .95rem; font-weight: 600; }
.server.off { border-style: dashed; background: none; }
.server.off ul, .server.off p { opacity: .4; }
ul { list-style: none; margin: 0; padding: 0; display: grid; gap: .4rem; align-content: start; }
li { padding: .35rem .6rem; border-radius: 7px; font: 500 .85rem var(--vp-font-family-mono); }
li.web { background: var(--vp-c-brand-1); color: var(--vp-c-bg); }
li.api { background: var(--vp-c-brand-soft); color: var(--vp-c-brand-1); }
button { padding: .4rem .5rem; border: 1px solid var(--vp-c-divider); border-radius: 7px; font-size: .85rem; font-weight: 500; }
button:hover { border-color: var(--vp-c-text-2); }
figcaption { min-height: 3em; line-height: 1.5; font-size: .95rem; display: flex; gap: .6rem; align-items: baseline; }
figcaption::before { content: ''; flex: none; width: .55em; height: .55em; border-radius: 50%; background: currentColor; }
.good { color: light-dark(#1f6b3f, #86cf9c); }
.wait { color: light-dark(#84560a, #e6bb6c); }
.bad { color: light-dark(#a92f22, #f09a8d); }
.hidden { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
.copy-enter-active { transition: opacity .4s, transform .4s; }
.copy-enter-from { opacity: 0; transform: translateY(-.6rem); }
@media (max-width: 480px) { .server { padding: .75rem .6rem; } }
@media (prefers-reduced-motion: reduce) { .copy-enter-active { transition: none; } }
</style>
