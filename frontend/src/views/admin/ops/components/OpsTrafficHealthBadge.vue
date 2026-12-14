<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { trafficHealth } from '../utils/accountTraffic'

defineProps<{ level: ReturnType<typeof trafficHealth> }>()
const { t } = useI18n()
const colors = {
  healthy: 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300',
  warning: 'bg-amber-50 text-amber-800 dark:bg-amber-900/30 dark:text-amber-300',
  critical: 'bg-rose-50 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300',
  limited: 'bg-blue-50 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300',
  idle: 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'
}
</script>

<template>
  <span class="inline-flex items-center rounded-md px-1.5 py-0.5 text-xs font-medium" :class="colors[level]">
    {{ t(`admin.ops.accountHealth.level.${level}`) }}
  </span>
</template>
