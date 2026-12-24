import { beforeAll, describe, expect, it } from 'vitest'
import i18n, { loadLocaleMessages } from '@/i18n'
import { proxyExpiryLabelKey } from '@/utils/proxyExpiry'

// 回归测试：直接走应用的 i18n 单例（createI18n legacy: false）与真实懒加载语言包，
// 经 vitest.config.ts 的 runtime-only vue-i18n 别名验证插值确实生效，
// 防止构建用错 runtime-only 版本（如 vue-i18n v9）时带参文案原样输出 {count}。
describe('vue-i18n runtime interpolation (runtime-only build)', () => {
  beforeAll(async () => {
    await loadLocaleMessages('zh')
    await loadLocaleMessages('en')
  })

  it('interpolates named params in zh strings rendered on ProxiesView', () => {
    i18n.global.locale.value = 'zh'

    expect(i18n.global.t('admin.groups.accountsCount', { count: 7 })).toBe('7 个账号')
    expect(i18n.global.t('admin.groups.accountsCount', { count: 0 })).toBe('0 个账号')
    expect(i18n.global.t('admin.proxies.qualityInline', { grade: 'A', score: 95 })).toBe('质量 A/95')

    // 12 天后到期 -> proxyExpiryLabelKey 返回 remainingDays（剩余 {days} 天）
    const expiresAt = new Date(Date.now() + 12 * 86400000).toISOString()
    const { key, params } = proxyExpiryLabelKey(expiresAt, 'active')
    expect(i18n.global.t(key, params)).toBe('剩余 12 天')
  })

  it('interpolates plural count passed as a number in zh and en', () => {
    i18n.global.locale.value = 'zh'
    expect(i18n.global.t('admin.proxies.selectorAccountCount', 3)).toBe('3 个账号')

    i18n.global.locale.value = 'en'
    expect(i18n.global.t('admin.proxies.selectorAccountCount', 3)).toBe('3 accounts')
  })
})
