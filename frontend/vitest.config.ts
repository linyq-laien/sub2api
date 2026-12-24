import { defineConfig } from 'vitest/config'
import { resolve } from 'path'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vue from '@vitejs/plugin-vue'

// 与 vite.config.ts 一致：runtime-only 别名要求已安装的 vue-i18n 主版本与 package.json 匹配。
function assertVueI18nRuntimeCompatible(): void {
  const frontendPkgPath = resolve(__dirname, 'package.json')
  const rootPkg = JSON.parse(readFileSync(frontendPkgPath, 'utf-8'))
  const expectedSpec: string = rootPkg.dependencies?.['vue-i18n'] ?? ''
  const requireFromFrontend = createRequire(frontendPkgPath)
  const installedPkgPath = requireFromFrontend.resolve('vue-i18n/package.json')
  const installedVersion: string = JSON.parse(readFileSync(installedPkgPath, 'utf-8')).version
  const expectedMajor = Number(expectedSpec.match(/\d+/)?.[0])
  const installedMajor = Number(installedVersion.split('.')[0])

  if (!Number.isInteger(installedMajor) || installedMajor < 10 || installedMajor !== expectedMajor) {
    throw new Error(
      `[vue-i18n] node_modules 中的 vue-i18n 版本为 ${installedVersion}，与 package.json 要求的 ` +
        `${expectedSpec} 不一致，runtime-only 插值会失效。请先执行 pnpm install --frozen-lockfile 同步依赖。`
    )
  }
}

assertVueI18nRuntimeCompatible()

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': resolve(__dirname, 'src'),
      'vue-i18n': 'vue-i18n/dist/vue-i18n.runtime.esm-bundler.js'
    }
  },
  test: {
    globals: true,
    environment: 'jsdom',
    setupFiles: ['./src/__tests__/setup.ts'],
    include: ['src/**/*.{test,spec}.{js,ts,jsx,tsx}'],
    exclude: ['node_modules', 'dist'],
    coverage: {
      provider: 'v8',
      reporter: ['text', 'json', 'html'],
      include: ['src/**/*.{js,ts,vue}'],
      exclude: [
        'node_modules',
        'src/**/*.d.ts',
        'src/**/*.spec.ts',
        'src/**/*.test.ts',
        'src/main.ts'
      ],
      thresholds: {
        global: {
          statements: 80,
          branches: 80,
          functions: 80,
          lines: 80
        }
      }
    }
  }
})
