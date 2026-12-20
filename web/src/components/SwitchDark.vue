<script setup lang="ts">
import { WeatherMoon24Regular, WeatherSunny24Regular } from '@vicons/fluent'
import { t } from '../i18n'

const props = defineProps<{
  isDark: boolean
}>()

const emit = defineEmits<{
  toggle: [next: boolean]
}>()

function onToggle() {
  emit('toggle', !props.isDark)
}
</script>

<template>
  <el-tooltip :content="isDark ? t('shell.theme.switchToLight') : t('shell.theme.switchToDark')" placement="bottom">
    <el-button
      circle
      class="theme-toggle"
      :aria-label="isDark ? t('shell.theme.switchToLight') : t('shell.theme.switchToDark')"
      @click="onToggle"
    >
      <el-icon v-if="isDark"><WeatherMoon24Regular /></el-icon>
      <el-icon v-else><WeatherSunny24Regular /></el-icon>
    </el-button>
  </el-tooltip>
</template>

<style scoped>
.theme-toggle {
  width: 38px;
  height: 38px;
  border-color: var(--ui-border);
  background: color-mix(in srgb, var(--ui-surface-muted) 82%, transparent);
  color: var(--ui-text-muted);
}

.theme-toggle:hover {
  border-color: color-mix(in srgb, var(--ui-primary) 48%, var(--ui-border));
  color: var(--ui-primary);
}
</style>
