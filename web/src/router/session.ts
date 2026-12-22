import { START_LOCATION, type NavigationGuard } from 'vue-router'
import { useAuthStore } from '../stores/auth'

export const sessionGuard: NavigationGuard = (to, from) => {
  const authStore = useAuthStore()
  // Home-screen shortcuts may launch the login URL even with a saved session.
  if (from === START_LOCATION && to.name === 'Login' && authStore.isAuthenticated) return '/'
  if (to.meta?.requiresAuth && !authStore.isAuthenticated) {
    return '/login'
  }
}
