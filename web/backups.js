(() => {
  const dirEl = document.querySelector('#bk-dir')
  const noteInput = document.querySelector('#bk-note')
  const createLocalBtn = document.querySelector('#bk-create-local')
  const createPortableBtn = document.querySelector('#bk-create-portable')
  const statusEl = document.querySelector('#bk-status')
  const reauthBanner = document.querySelector('#bk-reauth-banner')
  const reauthList = document.querySelector('#bk-reauth-list')

  const sectionsGrid = document.querySelector('#bk-sections-grid')
  const selectAllBtn = document.querySelector('#bk-select-all')
  const selectNoneBtn = document.querySelector('#bk-select-none')

  const uploadForm = document.querySelector('#bk-upload-form')
  const uploadFileInput = document.querySelector('#bk-upload-file')
  const listEl = document.querySelector('#bk-list')

  if (!listEl) return

  const kindLabels = {
    manual: { label: 'Ручной', cls: 'don-badge' },
    portable: { label: 'Переносимый', cls: 'don-badge is-ok' },
    auto: { label: 'Авто (день)', cls: 'don-badge' },
    pre_restore: { label: 'Перед откатом', cls: 'don-badge is-warn' }
  }

  const reauthLabels = {
    twitch: 'Twitch — войдите заново во вкладке «Главная и чат» (OAuth-токен привязан к Windows DPAPI).',
    donations: 'Провайдеры донатов — введите API-токены во вкладке «Донаты и события».',
    obs: 'OBS WebSocket — введите пароль профиля во вкладке «OBS и сцены».',
    tts_yandex: 'Yandex SpeechKit — введите API-ключ во вкладке «Озвучка (TTS)».'
  }

  let sectionsMeta = []
  let armedRestoreId = ''
  let armedTimer = null

  function clearEl(el) {
    while (el.firstChild) el.removeChild(el.firstChild)
  }

  function formatSize(bytes) {
    const b = Number(bytes) || 0
    if (b < 1024) return `${b} Б`
    if (b < 1024 * 1024) return `${Math.max(1, Math.round(b / 1024))} КБ`
    return `${(b / (1024 * 1024)).toFixed(2)} МБ`
  }

  function formatDate(iso) {
    if (!iso) return '—'
    const d = new Date(iso)
    return Number.isNaN(d.getTime()) ? iso : d.toLocaleString('ru-RU')
  }

  function selectedSections() {
    const boxes = sectionsGrid.querySelectorAll('input[type="checkbox"][data-bk-sec]')
    const out = []
    for (const cb of boxes) {
      if (cb.checked) out.push(cb.dataset.bkSec)
    }
    return out
  }

  function renderSections(sections) {
    const prevChecked = new Set(selectedSections())
    const hasPrev = sectionsGrid.querySelectorAll('input[type="checkbox"][data-bk-sec]').length > 0
    sectionsMeta = Array.isArray(sections) ? sections : []
    clearEl(sectionsGrid)
    for (const sec of sectionsMeta) {
      const label = document.createElement('label')
      label.className = 'checkbox-row'
      label.title = sec.description || ''
      const cb = document.createElement('input')
      cb.type = 'checkbox'
      cb.dataset.bkSec = sec.id
      cb.checked = hasPrev ? prevChecked.has(sec.id) : true
      const span = document.createElement('span')
      span.textContent = sec.label || sec.id
      label.append(cb, span)
      sectionsGrid.appendChild(label)
    }
  }

  function showReauth(items) {
    clearEl(reauthList)
    if (!Array.isArray(items) || !items.length) {
      reauthBanner.hidden = true
      return
    }
    for (const key of items) {
      const li = document.createElement('li')
      li.textContent = reauthLabels[key] || key
      reauthList.appendChild(li)
    }
    reauthBanner.hidden = false
  }

  function renderList(backups) {
    clearEl(listEl)
    if (!Array.isArray(backups) || !backups.length) {
      const li = document.createElement('li')
      li.className = 'meta'
      li.textContent = 'Бэкапов пока нет. Создайте первую резервную копию выше.'
      listEl.appendChild(li)
      return
    }
    for (const b of backups) {
      const m = b.manifest || {}
      const li = document.createElement('li')
      li.className = 'alerts-rule-card'

      const head = document.createElement('div')
      head.className = 'row'
      head.style.justifyContent = 'space-between'

      const left = document.createElement('div')
      left.className = 'row'
      const badgeMeta = kindLabels[m.kind] || { label: m.kind || 'Копия', cls: 'don-badge' }
      const badge = document.createElement('span')
      badge.className = badgeMeta.cls
      badge.textContent = badgeMeta.label
      const title = document.createElement('strong')
      title.textContent = formatDate(m.createdAt)
      left.append(badge, title)

      const size = document.createElement('span')
      size.className = 'meta'
      size.textContent = `${formatSize(b.sizeBytes)} · схема v${m.schemaVersion || '?'}`
      head.append(left, size)
      li.appendChild(head)

      const metaLine = document.createElement('p')
      metaLine.className = 'meta'
      metaLine.style.margin = '6px 0'
      const parts = [b.id]
      if (m.note) parts.push(`«${m.note}»`)
      if (m.secretsExcluded) parts.push('секреты исключены')
      metaLine.textContent = parts.join(' · ')
      li.appendChild(metaLine)

      const actions = document.createElement('div')
      actions.className = 'row'

      const dl = document.createElement('a')
      dl.className = 'chip-btn'
      dl.style.textDecoration = 'none'
      dl.href = `/backups/${encodeURIComponent(b.id)}/download`
      dl.download = b.fileName || `${b.id}.zip`
      dl.textContent = 'Скачать ZIP'

      const restoreBtn = document.createElement('button')
      restoreBtn.type = 'button'
      restoreBtn.className = armedRestoreId === b.id ? 'button-primary' : 'button-secondary'
      restoreBtn.textContent = armedRestoreId === b.id ? 'Подтвердить восстановление?' : 'Восстановить'
      restoreBtn.addEventListener('click', async () => {
        if (armedRestoreId !== b.id) {
          armedRestoreId = b.id
          if (armedTimer) clearTimeout(armedTimer)
          armedTimer = setTimeout(() => {
            armedRestoreId = ''
            loadBackups()
          }, 8000)
          await loadBackups()
          return
        }
        armedRestoreId = ''
        if (armedTimer) clearTimeout(armedTimer)
        const secs = selectedSections()
        if (!secs.length) {
          statusEl.textContent = 'Выберите хотя бы один раздел для восстановления.'
          return
        }
        restoreBtn.disabled = true
        statusEl.textContent = 'Проверяем контрольные суммы и восстанавливаем…'
        try {
          const resp = await fetch('/backups/restore', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ backupId: b.id, sections: secs })
          })
          if (!resp.ok) throw new Error(await resp.text())
          const res = await resp.json()
          statusEl.textContent = `Восстановлено разделов: ${(res.restoredSections || []).length}. Страховочная копия: ${res.safetyBackupId}.`
          showReauth(res.reauthRequired || [])
          await loadBackups()
        } catch (err) {
          statusEl.textContent = `Ошибка восстановления: ${err.message || ''}`
          restoreBtn.disabled = false
        }
      })

      const delBtn = document.createElement('button')
      delBtn.type = 'button'
      delBtn.className = 'button-danger'
      delBtn.textContent = 'Удалить'
      delBtn.addEventListener('click', async () => {
        try {
          const resp = await fetch(`/backups/${encodeURIComponent(b.id)}`, { method: 'DELETE' })
          if (!resp.ok) throw new Error(await resp.text())
          statusEl.textContent = `Бэкап ${b.id} удалён.`
          await loadBackups()
        } catch (err) {
          statusEl.textContent = `Ошибка удаления: ${err.message || ''}`
        }
      })

      actions.append(dl, restoreBtn, delBtn)
      li.appendChild(actions)
      listEl.appendChild(li)
    }
  }

  async function loadBackups() {
    try {
      const resp = await fetch('/backups', { cache: 'no-store' })
      if (!resp.ok) throw new Error(await resp.text())
      const data = await resp.json()
      if (dirEl && data.backupsDir) {
        dirEl.textContent = `Папка архивов: ${data.backupsDir} · Автокопий хранится: до ${data.retention || 10}`
      }
      renderSections(data.sections || [])
      renderList(data.backups || [])
    } catch {
      statusEl.textContent = 'Не удалось загрузить список резервных копий.'
    }
  }

  async function createBackup(portable) {
    createLocalBtn.disabled = true
    createPortableBtn.disabled = true
    statusEl.textContent = portable ? 'Создаём переносимый архив без секретов…' : 'Создаём локальную резервную копию…'
    try {
      const resp = await fetch('/backups/create', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ portable, note: noteInput.value.trim() })
      })
      if (!resp.ok) throw new Error(await resp.text())
      const info = await resp.json()
      noteInput.value = ''
      statusEl.textContent = portable
        ? `Переносимый архив создан: ${info.id} (${formatSize(info.sizeBytes)}).`
        : `Резервная копия создана: ${info.id} (${formatSize(info.sizeBytes)}).`
      await loadBackups()
    } catch (err) {
      statusEl.textContent = `Ошибка создания: ${err.message || ''}`
    } finally {
      createLocalBtn.disabled = false
      createPortableBtn.disabled = false
    }
  }

  createLocalBtn.addEventListener('click', () => createBackup(false))
  createPortableBtn.addEventListener('click', () => createBackup(true))

  selectAllBtn.addEventListener('click', () => {
    for (const cb of sectionsGrid.querySelectorAll('input[type="checkbox"][data-bk-sec]')) cb.checked = true
  })
  selectNoneBtn.addEventListener('click', () => {
    for (const cb of sectionsGrid.querySelectorAll('input[type="checkbox"][data-bk-sec]')) cb.checked = false
  })

  uploadForm.addEventListener('submit', async event => {
    event.preventDefault()
    if (!uploadFileInput.files || !uploadFileInput.files.length) return
    const secs = selectedSections()
    if (!secs.length) {
      statusEl.textContent = 'Выберите хотя бы один раздел для восстановления.'
      return
    }
    const fd = new FormData()
    fd.append('file', uploadFileInput.files[0])
    fd.append('sections', secs.join(','))
    statusEl.textContent = 'Проверяем загруженный ZIP и восстанавливаем…'
    try {
      const resp = await fetch('/backups/restore', { method: 'POST', body: fd })
      if (!resp.ok) throw new Error(await resp.text())
      const res = await resp.json()
      uploadFileInput.value = ''
      statusEl.textContent = `Архив восстановлен (${(res.restoredSections || []).length} разд.). Страховочная копия: ${res.safetyBackupId}.`
      showReauth(res.reauthRequired || [])
      await loadBackups()
    } catch (err) {
      statusEl.textContent = `Ошибка загрузки/восстановления: ${err.message || ''}`
    }
  })

  window.addEventListener('osd:sse', event => {
    const detail = event.detail
    if (!detail) return
    if (detail.topic === 'backup.updated' || detail.topic === 'backup.restored') {
      const panel = document.querySelector('#panel-backups')
      if (panel && !panel.hidden) loadBackups()
    }
  })

  window.addEventListener('osd:tab-change', event => {
    if (event.detail && event.detail.panelId === 'panel-backups') {
      loadBackups()
    }
  })
})()
