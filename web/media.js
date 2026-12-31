(() => {
  const previewFrame = document.querySelector('#mq-preview-frame')
  const pauseBtn = document.querySelector('#mq-pause')
  const skipBtn = document.querySelector('#mq-skip')
  const replayBtn = document.querySelector('#mq-replay')
  const randomBtn = document.querySelector('#mq-random')
  const clearBtn = document.querySelector('#mq-clear')
  const addObsBtn = document.querySelector('#mq-add-obs')
  const copyUrlBtn = document.querySelector('#mq-copy-url')
  const queueStatusEl = document.querySelector('#mq-queue-status')
  const waitingListEl = document.querySelector('#mq-waiting-list')

  const upgradeForm = document.querySelector('#mq-upgrade-form')
  const settingsForm = document.querySelector('#mq-settings-form')
  const enabledBox = document.querySelector('#mq-enabled')
  const defPresetSel = document.querySelector('#mq-default-preset')
  const modSel = document.querySelector('#mq-moderation')
  const cmdEnabledBox = document.querySelector('#mq-cmd-enabled')
  const cmdRoleSel = document.querySelector('#mq-cmd-role')
  const quoteDurInput = document.querySelector('#mq-quote-dur')
  const defVolInput = document.querySelector('#mq-default-vol')
  const saveRewTitleInput = document.querySelector('#mq-save-rew-title')
  const randRewTitleInput = document.querySelector('#mq-rand-rew-title')
  const settingsStatusEl = document.querySelector('#mq-settings-status')

  const quoteForm = document.querySelector('#mq-quote-form')
  const quoteTextInput = document.querySelector('#mq-quote-text')
  const quoteAuthorInput = document.querySelector('#mq-quote-author')
  const quoteGameInput = document.querySelector('#mq-quote-game')
  const quoteStatusSel = document.querySelector('#mq-quote-status')
  const quoteSearchInput = document.querySelector('#mq-quote-search')
  const quoteFilterSel = document.querySelector('#mq-quote-filter')
  const quoteListEl = document.querySelector('#mq-quote-list')
  const quoteStatusMsg = document.querySelector('#mq-quote-msg')

  const itemForm = document.querySelector('#mq-item-form')
  const itemNameInput = document.querySelector('#mq-item-name')
  const itemActionSel = document.querySelector('#mq-item-action')
  const itemPresetSel = document.querySelector('#mq-item-preset')
  const itemMediaSel = document.querySelector('#mq-item-media')
  const itemSoundSel = document.querySelector('#mq-item-sound')
  const itemTmplInput = document.querySelector('#mq-item-template')
  const itemDurInput = document.querySelector('#mq-item-dur')
  const itemVolInput = document.querySelector('#mq-item-vol')
  const itemRewardTitleInput = document.querySelector('#mq-item-reward-title')
  const itemRewardIdInput = document.querySelector('#mq-item-reward-id')
  const itemListEl = document.querySelector('#mq-item-list')
  const itemStatusEl = document.querySelector('#mq-item-status')

  const assetForm = document.querySelector('#mq-asset-form')
  const assetFileInput = document.querySelector('#mq-asset-file')
  const assetListEl = document.querySelector('#mq-asset-list')
  const assetStatusEl = document.querySelector('#mq-asset-status')

  if (!quoteForm) return

  let paused = false
  let assets = []

  const quoteStatusLabels = {
    pending: 'На модерации',
    approved: 'Одобрена',
    rejected: 'Отклонена'
  }

  function clearEl(el) {
    while (el.firstChild) el.removeChild(el.firstChild)
  }

  function postPreview(topic, payload) {
    if (!previewFrame || !previewFrame.contentWindow) return
    try {
      previewFrame.contentWindow.postMessage({
        type: 'osd.sse',
        topic,
        data: JSON.stringify(payload)
      }, location.origin)
    } catch {}
  }

  function renderQueue(q) {
    if (!q) return
    paused = Boolean(q.paused)
    pauseBtn.textContent = paused ? 'Продолжить' : 'Пауза'
    replayBtn.disabled = !q.hasReplay
    if (upgradeForm) upgradeForm.hidden = Boolean(q.scopeManageGranted)

    const curText = q.current ? `Сейчас играет: «${q.current.title}»` : (paused ? 'Очередь на паузе.' : 'Ожидание событий.')
    queueStatusEl.textContent = `${curText} · В очереди: ${(q.waiting || []).length} · На модерации: ${q.pendingQuotes || 0}`

    clearEl(waitingListEl)
    const waiting = Array.isArray(q.waiting) ? q.waiting : []
    if (!waiting.length) {
      const li = document.createElement('li')
      li.className = 'meta'
      li.textContent = 'Очередь пуста.'
      waitingListEl.appendChild(li)
      return
    }
    for (const e of waiting) {
      const li = document.createElement('li')
      li.className = 'row'
      li.style.justifyContent = 'space-between'
      const s = document.createElement('span')
      s.textContent = `${e.title}: ${e.body || ''}${e.freeReplay ? ' (повтор)' : ''}`
      li.appendChild(s)
      waitingListEl.appendChild(li)
    }
  }

  function populateAssetSelects() {
    const prevM = itemMediaSel.value
    const prevS = itemSoundSel.value
    clearEl(itemMediaSel)
    clearEl(itemSoundSel)
    const noM = document.createElement('option')
    noM.value = ''
    noM.textContent = 'Без картинки/видео'
    itemMediaSel.appendChild(noM)
    const noS = document.createElement('option')
    noS.value = ''
    noS.textContent = 'Без звука'
    itemSoundSel.appendChild(noS)

    for (const a of assets) {
      const opt = document.createElement('option')
      opt.value = a.url
      if (a.kind === 'audio') {
        opt.textContent = a.name
        itemSoundSel.appendChild(opt)
      } else {
        opt.textContent = `${a.kind === 'video' ? 'Видео' : 'Фото'}: ${a.name}`
        itemMediaSel.appendChild(opt)
      }
    }
    if (prevM) itemMediaSel.value = prevM
    if (prevS) itemSoundSel.value = prevS
  }

  function renderAssets() {
    populateAssetSelects()
    clearEl(assetListEl)
    if (!assets.length) {
      const li = document.createElement('li')
      li.className = 'meta'
      li.textContent = 'Загруженных файлов нет.'
      assetListEl.appendChild(li)
      return
    }
    for (const a of assets) {
      const li = document.createElement('li')
      li.className = 'row'
      li.style.justifyContent = 'space-between'
      const sp = document.createElement('span')
      sp.textContent = `${a.name} (${a.kind}, ${Math.max(1, Math.round(a.sizeBytes / 1024))} КБ)`
      const del = document.createElement('button')
      del.type = 'button'
      del.className = 'chip-btn'
      del.textContent = 'Удалить'
      del.addEventListener('click', async () => {
        const r = await fetch(`/media/assets/${encodeURIComponent(a.name)}`, { method: 'DELETE' })
        if (r.ok) {
          assetStatusEl.textContent = `Файл «${a.name}» удалён.`
          loadAssets()
        }
      })
      li.append(sp, del)
      assetListEl.appendChild(li)
    }
  }

  function renderQuotes(quotes) {
    clearEl(quoteListEl)
    if (!quotes.length) {
      const li = document.createElement('li')
      li.className = 'meta'
      li.textContent = 'Цитат не найдено.'
      quoteListEl.appendChild(li)
      return
    }
    for (const q of quotes) {
      const li = document.createElement('li')
      li.className = 'alerts-rule-card'
      const top = document.createElement('div')
      top.className = 'row'
      top.style.justifyContent = 'space-between'
      const head = document.createElement('strong')
      head.textContent = `#${q.id} · ${quoteStatusLabels[q.status] || q.status}`
      const meta = document.createElement('span')
      meta.className = 'meta'
      meta.textContent = [q.author ? `автор: ${q.author}` : '', q.submitter ? `добавил: ${q.submitter}` : '', q.game ? q.game : ''].filter(Boolean).join(' · ')
      top.append(head, meta)

      const body = document.createElement('p')
      body.style.margin = '6px 0'
      body.textContent = q.text

      const btns = document.createElement('div')
      btns.className = 'row'
      if (q.status !== 'approved') {
        const app = document.createElement('button')
        app.type = 'button'
        app.className = 'button-primary'
        app.textContent = 'Одобрить'
        app.addEventListener('click', async () => {
          const r = await fetch(`/quotes/${q.id}`, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ status: 'approved' })
          })
          if (r.ok) {
            quoteStatusMsg.textContent = `Цитата #${q.id} одобрена.`
            loadQuotes()
            loadQueue()
          }
        })
        btns.appendChild(app)
      }
      if (q.status !== 'rejected') {
        const rej = document.createElement('button')
        rej.type = 'button'
        rej.className = 'chip-btn'
        rej.textContent = 'Отклонить'
        rej.addEventListener('click', async () => {
          const r = await fetch(`/quotes/${q.id}`, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ status: 'rejected' })
          })
          if (r.ok) {
            quoteStatusMsg.textContent = `Цитата #${q.id} отклонена.`
            loadQuotes()
            loadQueue()
          }
        })
        btns.appendChild(rej)
      }
      const play = document.createElement('button')
      play.type = 'button'
      play.className = 'button-secondary'
      play.textContent = 'Показать'
      play.disabled = q.status !== 'approved'
      play.addEventListener('click', async () => {
        const r = await fetch(`/quotes/${q.id}/play`, { method: 'POST' })
        quoteStatusMsg.textContent = r.ok ? `Цитата #${q.id} поставлена в очередь.` : 'Нельзя показать неодобренную цитату.'
      })
      const del = document.createElement('button')
      del.type = 'button'
      del.className = 'button-danger'
      del.textContent = 'Удалить'
      del.addEventListener('click', async () => {
        const r = await fetch(`/quotes/${q.id}`, { method: 'DELETE' })
        if (r.ok) {
          quoteStatusMsg.textContent = `Цитата #${q.id} удалена.`
          loadQuotes()
          loadQueue()
        }
      })
      btns.append(play, del)
      li.append(top, body, btns)
      quoteListEl.appendChild(li)
    }
  }

  function renderItems(items) {
    clearEl(itemListEl)
    if (!items.length) {
      const li = document.createElement('li')
      li.className = 'meta'
      li.textContent = 'Привязанных медиа-элементов нет.'
      itemListEl.appendChild(li)
      return
    }
    for (const it of items) {
      const li = document.createElement('li')
      li.className = 'alerts-rule-card'
      const top = document.createElement('div')
      top.className = 'row'
      top.style.justifyContent = 'space-between'
      const title = document.createElement('strong')
      title.textContent = `${it.name} · ${it.preset}`
      const meta = document.createElement('span')
      meta.className = 'meta'
      meta.textContent = it.rewardTitle ? `Награда: ${it.rewardTitle}` : `Действие: ${it.actionKind}`
      top.append(title, meta)

      const btns = document.createElement('div')
      btns.className = 'row'
      const play = document.createElement('button')
      play.type = 'button'
      play.className = 'button-secondary'
      play.textContent = 'Тест'
      play.addEventListener('click', async () => {
        const r = await fetch(`/media/items/${encodeURIComponent(it.id)}/play`, { method: 'POST' })
        itemStatusEl.textContent = r.ok ? `«${it.name}» добавлен в очередь.` : 'Ошибка запуска.'
      })
      const del = document.createElement('button')
      del.type = 'button'
      del.className = 'button-danger'
      del.textContent = 'Удалить'
      del.addEventListener('click', async () => {
        const r = await fetch(`/media/items/${encodeURIComponent(it.id)}`, { method: 'DELETE' })
        if (r.ok) {
          itemStatusEl.textContent = `«${it.name}» удалён.`
          loadItems()
        }
      })
      btns.append(play, del)
      li.append(top, btns)
      itemListEl.appendChild(li)
    }
  }

  async function loadSettings() {
    const r = await fetch('/media/settings', { cache: 'no-store' })
    if (!r.ok) return
    const cfg = await r.json()
    enabledBox.checked = cfg.enabled !== false
    defPresetSel.value = cfg.defaultPreset || 'classic'
    modSel.value = cfg.quoteModeration || 'manual'
    cmdEnabledBox.checked = cfg.quoteCommandEnabled !== false
    cmdRoleSel.value = cfg.quoteCommandRole || 'everyone'
    quoteDurInput.value = String(cfg.defaultQuoteDurationMs || 6000)
    defVolInput.value = String(Math.round((cfg.defaultVolume ?? 0.85) * 100))
    saveRewTitleInput.value = cfg.saveQuoteRewardTitle || ''
    randRewTitleInput.value = cfg.randomQuoteRewardTitle || ''
  }

  async function loadQueue() {
    const r = await fetch('/media/queue', { cache: 'no-store' })
    if (r.ok) renderQueue(await r.json())
  }

  async function loadQuotes() {
    const params = new URLSearchParams()
    if (quoteSearchInput.value.trim()) params.set('q', quoteSearchInput.value.trim())
    if (quoteFilterSel.value) params.set('status', quoteFilterSel.value)
    const r = await fetch(`/quotes?${params.toString()}`, { cache: 'no-store' })
    if (r.ok) {
      const d = await r.json()
      renderQuotes(Array.isArray(d.quotes) ? d.quotes : [])
    }
  }

  async function loadItems() {
    const r = await fetch('/media/items', { cache: 'no-store' })
    if (r.ok) {
      const d = await r.json()
      renderItems(Array.isArray(d.items) ? d.items : [])
    }
  }

  async function loadAssets() {
    const r = await fetch('/media/assets', { cache: 'no-store' })
    if (r.ok) {
      const d = await r.json()
      assets = Array.isArray(d.assets) ? d.assets : []
      renderAssets()
    }
  }

  function loadAll() {
    loadSettings()
    loadQueue()
    loadQuotes()
    loadItems()
    loadAssets()
  }

  settingsForm.addEventListener('submit', async event => {
    event.preventDefault()
    const r = await fetch('/media/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        enabled: enabledBox.checked,
        defaultPreset: defPresetSel.value,
        quoteModeration: modSel.value,
        quoteCommandEnabled: cmdEnabledBox.checked,
        quoteCommandRole: cmdRoleSel.value,
        defaultQuoteDurationMs: Number(quoteDurInput.value || 6000),
        defaultVolume: Number(defVolInput.value || 85) / 100,
        saveQuoteRewardTitle: saveRewTitleInput.value.trim(),
        randomQuoteRewardTitle: randRewTitleInput.value.trim()
      })
    })
    settingsStatusEl.textContent = r.ok ? 'Настройки цитат и медиа сохранены.' : 'Ошибка сохранения.'
  })

  quoteForm.addEventListener('submit', async event => {
    event.preventDefault()
    const r = await fetch('/quotes', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        text: quoteTextInput.value.trim(),
        author: quoteAuthorInput.value.trim(),
        game: quoteGameInput.value.trim(),
        status: quoteStatusSel.value
      })
    })
    if (r.ok) {
      quoteTextInput.value = ''
      quoteAuthorInput.value = ''
      quoteGameInput.value = ''
      quoteStatusMsg.textContent = 'Цитата добавлена.'
      loadQuotes()
      loadQueue()
    } else {
      quoteStatusMsg.textContent = 'Ошибка добавления цитаты.'
    }
  })

  quoteSearchInput.addEventListener('input', loadQuotes)
  quoteFilterSel.addEventListener('change', loadQuotes)

  itemForm.addEventListener('submit', async event => {
    event.preventDefault()
    const r = await fetch('/media/items', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: itemNameInput.value.trim(),
        actionKind: itemActionSel.value,
        preset: itemPresetSel.value,
        mediaUrl: itemMediaSel.value,
        soundUrl: itemSoundSel.value,
        textTemplate: itemTmplInput.value.trim(),
        durationMs: Number(itemDurInput.value || 6000),
        volume: Number(itemVolInput.value || 85) / 100,
        rewardTitle: itemRewardTitleInput.value.trim(),
        rewardId: itemRewardIdInput.value.trim(),
        enabled: true
      })
    })
    if (r.ok) {
      itemNameInput.value = ''
      itemTmplInput.value = ''
      itemRewardTitleInput.value = ''
      itemRewardIdInput.value = ''
      itemStatusEl.textContent = 'Медиа-элемент сохранён.'
      loadItems()
    } else {
      itemStatusEl.textContent = 'Ошибка сохранения элемента.'
    }
  })

  assetForm.addEventListener('submit', async event => {
    event.preventDefault()
    if (!assetFileInput.files || !assetFileInput.files.length) return
    const fd = new FormData()
    fd.append('file', assetFileInput.files[0])
    const r = await fetch('/media/assets', { method: 'POST', body: fd })
    if (r.ok) {
      assetFileInput.value = ''
      assetStatusEl.textContent = 'Файл загружен.'
      loadAssets()
    } else {
      assetStatusEl.textContent = 'Ошибка загрузки файла.'
    }
  })

  pauseBtn.addEventListener('click', async () => {
    const r = await fetch('/media/queue/pause', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paused: !paused })
    })
    if (r.ok) renderQueue(await r.json())
  })
  skipBtn.addEventListener('click', () => fetch('/media/queue/skip', { method: 'POST' }))
  replayBtn.addEventListener('click', async () => {
    const r = await fetch('/media/queue/replay', { method: 'POST', body: '{}' })
    queueStatusEl.textContent = r.ok ? 'Бесплатный повтор поставлен в очередь.' : 'Нечего повторять.'
  })
  randomBtn.addEventListener('click', async () => {
    const r = await fetch('/quotes/random', { method: 'POST' })
    if (!r.ok) queueStatusEl.textContent = 'Одобренных цитат пока нет.'
  })
  clearBtn.addEventListener('click', async () => {
    const r = await fetch('/media/queue/clear', { method: 'POST' })
    if (r.ok) renderQueue(await r.json())
  })
  copyUrlBtn.addEventListener('click', async () => {
    const url = `${location.origin}/overlay/media`
    try {
      await navigator.clipboard.writeText(url)
      queueStatusEl.textContent = 'Ссылка скопирована.'
    } catch {
      queueStatusEl.textContent = url
    }
  })
  addObsBtn.addEventListener('click', async () => {
    const r = await fetch('/obs/add-source', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        sourceName: 'OSD — Цитаты и медиа',
        url: '/overlay/media',
        width: 1920,
        height: 1080,
        refresh: true
      })
    })
    queueStatusEl.textContent = r.ok ? 'Источник «OSD — Цитаты и медиа» добавлен в OBS (1920×1080).' : 'OBS недоступен.'
  })

  window.addEventListener('osd:sse', event => {
    const detail = event.detail
    if (!detail) return
    try {
      if (detail.topic === 'media.play') postPreview('media.play', JSON.parse(detail.data))
      else if (detail.topic === 'media.skip') postPreview('media.skip', {})
      else if (detail.topic === 'media.queue') renderQueue(JSON.parse(detail.data))
      else if (detail.topic === 'media.quotes') loadQuotes()
      else if (detail.topic === 'media.items') loadItems()
    } catch {}
  })

  window.addEventListener('osd:tab-change', event => {
    if (event.detail && event.detail.panelId === 'panel-media') {
      loadAll()
    }
  })
})()
