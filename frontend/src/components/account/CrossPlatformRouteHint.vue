<template>
  <a
    v-if="!authStore.isSimpleMode"
    href="/admin/groups"
    target="_blank"
    rel="noopener noreferrer"
    class="mt-1 inline-block text-xs font-medium text-purple-700 underline underline-offset-2 dark:text-purple-300"
  >{{ t('admin.accounts.crossPlatformRouteHint') }}</a>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const authStore = useAuthStore()
</script>
