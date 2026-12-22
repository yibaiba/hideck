import assert from 'node:assert/strict'
import test from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { sessionGuard } from '../src/router/session'
import { useAuthStore } from '../src/stores/auth'

test('cold launch from a saved login URL honors persisted auth and explicit logout', async (context) => {
  const storage = new Map<string, string>()
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key)
    }
  })
  context.after(() => { delete (globalThis as { localStorage?: unknown }).localStorage })
  setActivePinia(createPinia())
  useAuthStore().applyToken('saved-session')
  for (const expected of ['/', '/login']) {
    setActivePinia(createPinia())
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/login', name: 'Login', component: {} },
        { path: '/', name: 'Dashboard', component: {}, meta: { requiresAuth: true } }
      ]
    })
    router.beforeEach(sessionGuard)
    await router.push('/login')
    assert.equal(router.currentRoute.value.path, expected)
    useAuthStore().logout()
    await router.push('/login')
    assert.equal(router.currentRoute.value.path, '/login')
    await router.push('/')
    assert.equal(router.currentRoute.value.path, '/login')
  }
})
