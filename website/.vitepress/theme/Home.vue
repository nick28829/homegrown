<script setup lang="ts">
import { withBase } from 'vitepress'
import Garden from './Garden.vue'

const points = [
  { title: 'Any server, anywhere', text: 'Cloud VMs, rack servers and Raspberry Pis join one encrypted network, also from behind a home router.', page: 'first-garden', more: 'Set up a garden' },
  { title: 'Bad updates undo themselves', text: 'New versions start next to the old one. If it does not work, the garden goes back to the one before.', page: 'apps', more: 'Deploy apps' },
  { title: 'HTTPS without extra work', text: 'Name a domain, point its DNS record at a gateway, and the certificate comes by itself.', page: 'domains', more: 'Use your domain' },
  { title: 'Servers that look after themselves', text: 'Security updates install every day. If one needs a restart, servers take turns at night.', page: 'servers', more: 'Run a garden' },
  { title: 'Made for a team', text: 'Projects, roles, a second factor, tokens for CI, and a record of who changed what.', page: 'people', more: 'Work together' },
  { title: 'As code, if you like', text: 'The web interface, the command line and the OpenTofu provider can do the same things.', page: 'opentofu', more: 'Use OpenTofu' },
]
</script>

<template>
  <main class="home">
    <section class="first">
      <div>
        <h1>Your own servers, one private cloud</h1>
        <p class="lead">Homegrown runs your containers across the servers you already have, and keeps them running when one fails.</p>
        <p class="actions">
          <a class="main" :href="withBase('/docs/first-garden')">Set up your first garden</a>
          <a :href="withBase('/docs/what-is-homegrown')">What it can do today</a>
        </p>
        <p class="early">Early stage: there is no release yet, and volumes have no backup. Databases and object storage are planned.</p>
      </div>
      <Garden />
    </section>

    <section class="steps" aria-labelledby="steps">
      <h2 id="steps">From empty servers to a running app</h2>
      <ol>
        <li><p>Create a garden on the first server.</p><code>sudo homegrown init</code></li>
        <li><p>Create a token, and join from the next one.</p><code>sudo homegrown join hg1.…</code></li>
        <li><p>Say what should run. The garden decides where.</p><code>homegrown deploy web --image nginx:alpine --port 80 --replicas 2</code></li>
      </ol>
    </section>

    <section class="points" aria-label="What you get">
      <div v-for="p in points" :key="p.page">
        <h3>{{ p.title }}</h3>
        <p>{{ p.text }}</p>
        <a :href="withBase('/docs/' + p.page)">{{ p.more }}</a>
      </div>
    </section>
  </main>
</template>

<style scoped>
.home { max-width: 72rem; margin: 0 auto; padding: clamp(2.5rem, 7vw, 5.5rem) 1.5rem 5rem; display: grid; gap: clamp(3.5rem, 8vw, 6rem); }
.first { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.05fr); gap: 2.5rem clamp(2rem, 5vw, 4.5rem); align-items: center; }
h1 { font-size: clamp(2.2rem, 5.2vw, 3.6rem); line-height: 1.05; font-weight: 700; letter-spacing: -.03em; text-wrap: balance; }
.lead { margin: 1.25rem 0 1.75rem; font-size: 1.2rem; line-height: 1.5; color: var(--vp-c-text-2); max-width: 34ch; }
.actions { display: flex; flex-wrap: wrap; gap: .75rem 1.5rem; align-items: center; margin: 0; }
.actions a { font-weight: 600; color: var(--vp-c-brand-1); }
.actions a:hover { text-decoration: underline; text-underline-offset: .2em; }
.actions .main { padding: .65rem 1.2rem; border-radius: 9px; background: var(--vp-c-brand-1); color: var(--vp-c-bg); }
.actions .main:hover { background: var(--vp-c-brand-2); text-decoration: none; }
.early { margin: 1.75rem 0 0; font-size: .9rem; line-height: 1.5; color: var(--vp-c-text-2); max-width: 44ch; }
h2 { font-size: 1.6rem; line-height: 1.25; font-weight: 650; letter-spacing: -.015em; margin-bottom: 1.5rem; }
.steps ol { counter-reset: step; list-style: none; margin: 0; padding: 0; border-top: 1px solid var(--vp-c-divider); }
.steps li { counter-increment: step; display: grid; grid-template-columns: 1.5rem minmax(0, 1fr) minmax(0, 1.6fr); gap: .5rem 1rem; align-items: baseline; padding: 1rem 0; border-bottom: 1px solid var(--vp-c-divider); }
.steps li::before { content: counter(step); color: var(--vp-c-text-2); font-variant-numeric: tabular-nums; }
.steps p { margin: 0; }
code { font: .9rem/1.5 var(--vp-font-family-mono); color: var(--vp-c-brand-1); overflow-wrap: anywhere; }
.points { display: grid; grid-template-columns: repeat(auto-fit, minmax(17rem, 1fr)); gap: 2.5rem 2.5rem; }
h3 { font-size: 1.05rem; font-weight: 650; }
.points p { margin: .4rem 0 .6rem; line-height: 1.55; color: var(--vp-c-text-2); }
.points a { font-weight: 500; color: var(--vp-c-brand-1); text-decoration: underline; text-underline-offset: .2em; text-decoration-thickness: 1px; }
@media (max-width: 860px) {
  .first { grid-template-columns: minmax(0, 1fr); }
  .steps li { grid-template-columns: 1.5rem minmax(0, 1fr); }
  .steps code { grid-column: 2; }
}
</style>
