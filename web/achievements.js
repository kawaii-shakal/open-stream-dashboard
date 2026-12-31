(() => {
  const summaryEl = document.querySelector('#ach-summary')
  const previewFrame = document.querySelector('#ach-preview-frame')
  const recalcBtn = document.querySelector('#ach-recalc')
  const testBtn = document.querySelector('#ach-test')
  const copyUrlBtn = document.querySelector('#ach-copy-url')
  const addObsBtn = document.querySelector('#ach-add-obs')
  const actionStatusEl = document.querySelector('#ach-action-status')

  const settingsForm = document.querySelector('#ach-settings-form')
  const enabledBox = document.querySelector('#ach-enabled')
  const positionSel = document.querySelector('#ach-position')
  const durationInput = document.querySelector('#ach-duration')
  const soundSel = document.querySelector('#ach-sound')
  const volumeInput = document.querySelector('#ach-volume')
  const fontSel = document.querySelector('#ach-font')
  const accentInput = document.querySelector('#ach-accent')
  const textInput = document.querySelector('#ach-text-color')
  const bgInput = document.querySelector('#ach-bg-color')
  const announceBox = document.querySelector('#ach-announce')
  const announceTmplInput = document.querySelector('#ach-announce-tmpl')
  const settingsStatusEl = document.querySelector('#ach-settings-status')

  const createForm = document.querySelector('#ach-create-form')
  const cTitle = document.querySelector('#ach-c-title')
  const cDesc = document.querySelector('#ach-c-desc')
  const cIcon = document.querySelector('#ach-c-icon')
  const cCond = document.querySelector('#ach-c-cond')
  const cThreshold = document.querySelector('#ach-c-threshold')
  const cKeyword = document.querySelector('#ach-c-keyword')
  const cTier = document.querySelector('#ach-c-tier')
  const cBonus = document.querySelector('#ach-c-bonus')
  const cSecret = document.querySelector('#ach-c-secret')
  const createStatusEl = document.querySelector('#ach-create-status')

  const filterSel = document.querySelector('#ach-filter')
  const listEl = document.querySelector('#ach-list')
  const recentEl = document.querySelector('#ach-recent')

  if (!createForm || !listEl) return

  const tierLabels = {
    bronze: 'Бронза',
    silver: 'Серебро',
    gold: 'Золото'
  }
  const condLabels = {
    chat_messages: 'Сообщений в чате',
    chat_days: 'Дней в чате',
    chat_first: 'Первый за день',
    chat_length: 'Длина сообщения',
    chat_emotes: 'Эмоутов в чате',
    chat_keyword: 'Ключевое слово',
    donations_count: 'Кол-во донатов',
    donations_total: 'Сумма донатов',
    donation_single: 'Разовый донат',
    subs_count: 'Подписок',
    gifts_given: 'Подарено подписок',
    bits_total: 'Bits всего',
    raids_count: 'Кол-во рейдов',
    raid_viewers: 'Зрителей в рейде',
    follows: 'Фоллоу',
    redemptions_count: 'Наград за баллы',
    gacha_pulls: 'Открытий гачи'
  }

  let catalog = []
  let recentUnlocks = []
  let activeViewers = 0

  function clearEl(el) {
    while (el.firstChild) el.removeChild(el.firstChild)
  }

  function postPreview(topic, payload) {
    try {
      if (previewFrame && previewFrame.contentWindow) {
        previewFrame.contentWindow.postMessage({
          type: 'osd.sse',
          topic,
          data: JSON.stringify(payload)
        }, location.origin)
      }
    } catch {
      // Ignore detached iframe.
    }
  }

  async function api(url, opts) {
    const res = await fetch(url, opts)
    if (!res.ok) {
      const msg = (await res.text()).trim()
      throw new Error(msg || `HTTP ${res.status}`)
    }
    if (res.status === 204) return null
    return res.json()
  }

  function fillSettings(cfg) {
    if (!cfg) return
    enabledBox.checked = !!cfg.enabled
    positionSel.value = cfg.position || 'bottom-right'
    durationInput.value = cfg.durationMs || 5500
    soundSel.value = cfg.sound || 'levelup'
    volumeInput.value = cfg.volume ?? 0.75
    fontSel.value = cfg.fontFamily || 'system'
    accentInput.value = cfg.accentColor || '#abf2d0'
    textInput.value = cfg.textColor || '#f2eff8'
    bgInput.value = cfg.bgColor || '#15141e'
    announceBox.checked = !!cfg.announceChat
    announceTmplInput.value = cfg.announceTemplate || ''
  }

  function renderSummary() {
    const builtIn = catalog.filter(a => a.builtIn).length
    const custom = catalog.length - builtIn
    const unlockedRules = catalog.filter(a => a.unlockedCount > 0).length
    summaryEl.textContent = `Всего достижений: ${catalog.length} (встроенных: ${builtIn}, своих: ${custom}) · Открыто хотя бы раз: ${unlockedRules} · Активных зрителей (без ботов): ${activeViewers}`
  }

  function renderCatalog() {
    clearEl(listEl)
    const f = filterSel.value || 'all'
    const rows = catalog.filter(a => {
      if (f === 'custom') return !a.builtIn
      if (f === 'unlocked') return a.unlockedCount > 0
      if (f === 'secret') return a.secret
      if (f === 'bronze' || f === 'silver' || f === 'gold') return a.tier === f
      return true
    })
    if (!rows.length) {
      const li = document.createElement('li')
      li.className = 'hint'
      li.textContent = 'По выбранному фильтру достижений нет.'
      listEl.appendChild(li)
      return
    }
    for (const a of rows) {
      const li = document.createElement('li')
      li.className = 'alerts-rule-card'

      const head = document.createElement('div')
      head.className = 'row'
      head.style.justifyContent = 'space-between'

      const left = document.createElement('strong')
      left.textContent = `${a.icon || '🏆'} ${a.title}`

      const badges = document.createElement('div')
      badges.className = 'row'

      const tierBadge = document.createElement('span')
      tierBadge.className = 'don-badge'
      tierBadge.textContent = tierLabels[a.tier] || a.tier
      badges.appendChild(tierBadge)

      if (a.secret) {
        const sBadge = document.createElement('span')
        sBadge.className = 'don-badge'
        sBadge.textContent = 'Секрет'
        badges.appendChild(sBadge)
      }
      if (!a.builtIn) {
        const cBadge = document.createElement('span')
        cBadge.className = 'don-badge'
        cBadge.textContent = 'Своё'
        badges.appendChild(cBadge)
      }
      const rarBadge = document.createElement('span')
      rarBadge.className = 'don-badge'
      rarBadge.textContent = `${Number(a.rarityPercent || 0).toFixed(1)}% (${a.unlockedCount || 0})`
      badges.appendChild(rarBadge)

      head.appendChild(left)
      head.appendChild(badges)
      li.appendChild(head)

      const desc = document.createElement('p')
      desc.className = 'hint'
      const kwPart = a.conditionType === 'chat_keyword' && a.keyword ? ` «${a.keyword}»` : ''
      desc.textContent = `${a.description} — ${condLabels[a.conditionType] || a.conditionType}: ${a.threshold}${kwPart}`
      li.appendChild(desc)

      const actions = document.createElement('div')
      actions.className = 'row'

      const toggleBtn = document.createElement('button')
      toggleBtn.type = 'button'
      toggleBtn.className = 'chip-btn'
      toggleBtn.textContent = a.enabled ? 'Выключить' : 'Включить'
      toggleBtn.addEventListener('click', async () => {
        try {
          await api(`/achievements/${encodeURIComponent(a.id)}`, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
              title: a.title,
              description: a.description,
              icon: a.icon,
              conditionType: a.conditionType,
              threshold: a.threshold,
              keyword: a.keyword || '',
              tier: a.tier,
              secret: a.secret,
              bonusReward: a.bonusReward || '',
              enabled: !a.enabled
            })
          })
          await loadAll()
        } catch (err) {
          actionStatusEl.textContent = `Ошибка: ${err.message}`
        }
      })
      actions.appendChild(toggleBtn)

      if (!a.builtIn) {
        const delBtn = document.createElement('button')
        delBtn.type = 'button'
        delBtn.className = 'button-danger'
        delBtn.textContent = 'Удалить'
        delBtn.addEventListener('click', async () => {
          try {
            await api(`/achievements/${encodeURIComponent(a.id)}`, { method: 'DELETE' })
            await loadAll()
          } catch (err) {
            actionStatusEl.textContent = `Ошибка удаления: ${err.message}`
          }
        })
        actions.appendChild(delBtn)
      }

      li.appendChild(actions)
      listEl.appendChild(li)
    }
  }

  function renderRecent() {
    clearEl(recentEl)
    if (!recentUnlocks.length) {
      const li = document.createElement('li')
      li.className = 'hint'
      li.textContent = 'Пока нет открытых достижений. Нажмите «Пересчитать историю» после накопления сообщений или донатов.'
      recentEl.appendChild(li)
      return
    }
    for (const u of recentUnlocks) {
      const li = document.createElement('li')
      li.className = 'alerts-rule-card'
      const line = document.createElement('span')
      line.textContent = `${u.icon || '🏆'} ${u.viewerName || u.viewerLogin} — «${u.title}» (${Number(u.rarityPercent || 0).toFixed(1)}%)`
      li.appendChild(line)
      recentEl.appendChild(li)
    }
  }

  async function loadAll() {
    try {
      const data = await api('/achievements')
      activeViewers = data.activeViewers || 0
      catalog = Array.isArray(data.achievements) ? data.achievements : []
      recentUnlocks = Array.isArray(data.recentUnlocks) ? data.recentUnlocks : []
      fillSettings(data.settings)
      renderSummary()
      renderCatalog()
      renderRecent()
    } catch (err) {
      summaryEl.textContent = `Ошибка загрузки достижений: ${err.message}`
    }
  }

  function syncKeywordState() {
    const needKw = cCond.value === 'chat_keyword'
    cKeyword.required = needKw
    cKeyword.disabled = !needKw
  }

  cCond.addEventListener('change', syncKeywordState)
  filterSel.addEventListener('change', renderCatalog)

  recalcBtn.addEventListener('click', async () => {
    actionStatusEl.textContent = 'Пересчитываем достижения по истории…'
    try {
      const res = await api('/achievements/recalculate', { method: 'POST', body: '{}' })
      actionStatusEl.textContent = `Готово: проверено правил ${res.evaluatedRules}, зрителей ${res.activeViewers}, новых открытий ${res.newUnlocks}, удалено ботов ${res.purgedBots}.`
      await loadAll()
    } catch (err) {
      actionStatusEl.textContent = `Ошибка пересчёта: ${err.message}`
    }
  })

  testBtn.addEventListener('click', async () => {
    try {
      const ev = await api('/achievements/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: 'Легенда теста',
          description: 'Пример всплывающего уведомления в OBS',
          icon: '🏆',
          tier: 'gold',
          viewerName: 'ТестовыйЗритель'
        })
      })
      postPreview('achievements.unlock', ev)
      actionStatusEl.textContent = 'Тестовое уведомление отправлено в оверлей.'
    } catch (err) {
      actionStatusEl.textContent = `Ошибка теста: ${err.message}`
    }
  })

  copyUrlBtn.addEventListener('click', async () => {
    const url = `${location.origin}/overlay/achievements`
    try {
      await navigator.clipboard.writeText(url)
      actionStatusEl.textContent = `Ссылка скопирована: ${url}`
    } catch {
      actionStatusEl.textContent = url
    }
  })

  addObsBtn.addEventListener('click', async () => {
    try {
      await api('/obs/add-source', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          sourceName: 'OSD — Достижения',
          url: '/overlay/achievements',
          width: 520,
          height: 140,
          refresh: true
        })
      })
      actionStatusEl.textContent = 'Источник добавлен в OBS (520×140).'
    } catch (err) {
      actionStatusEl.textContent = `OBS недоступен: ${err.message}`
    }
  })

  settingsForm.addEventListener('submit', async event => {
    event.preventDefault()
    try {
      const saved = await api('/achievements/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          enabled: enabledBox.checked,
          position: positionSel.value,
          durationMs: Number(durationInput.value) || 5500,
          sound: soundSel.value,
          volume: Number(volumeInput.value),
          fontFamily: fontSel.value,
          accentColor: accentInput.value,
          textColor: textInput.value,
          bgColor: bgInput.value,
          announceChat: announceBox.checked,
          announceTemplate: announceTmplInput.value.trim()
        })
      })
      fillSettings(saved)
      postPreview('achievements.settings', saved)
      settingsStatusEl.textContent = 'Настройки сохранены.'
    } catch (err) {
      settingsStatusEl.textContent = `Ошибка: ${err.message}`
    }
  })

  createForm.addEventListener('submit', async event => {
    event.preventDefault()
    try {
      await api('/achievements', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: cTitle.value.trim(),
          description: cDesc.value.trim(),
          icon: cIcon.value.trim() || '🏆',
          conditionType: cCond.value,
          threshold: Number(cThreshold.value) || 1,
          keyword: cCond.value === 'chat_keyword' ? cKeyword.value.trim() : '',
          tier: cTier.value,
          bonusReward: cBonus.value.trim(),
          secret: cSecret.checked,
          enabled: true
        })
      })
      createForm.reset()
      cIcon.value = '🏆'
      cThreshold.value = '1'
      syncKeywordState()
      createStatusEl.textContent = 'Достижение создано.'
      await loadAll()
    } catch (err) {
      createStatusEl.textContent = `Ошибка: ${err.message}`
    }
  })

  window.addEventListener('osd:sse', event => {
    const detail = event.detail || {}
    if (detail.topic === 'achievements.unlock' || detail.topic === 'achievements.updated') {
      loadAll()
    } else if (detail.topic === 'achievements.settings') {
      try {
        fillSettings(JSON.parse(detail.data))
      } catch {
        // Ignore malformed payload.
      }
    }
  })

  syncKeywordState()
  loadAll()
})()
