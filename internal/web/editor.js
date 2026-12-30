const form = $('#editor form');
const fields = Object.fromEntries([...form.elements].filter(el => el.name).map(el => [el.name, el]));
const f = fields;
let editor;
for (const [key, title] of Object.entries(weekdays)) f.weekday.add(new Option(title, key));

async function api(action, payload) {
  const response = await fetch('/api/editor/' + action, {
    method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify(payload)
  });
  if (!response.ok) throw new Error(await response.text() || 'Ошибка сервера');
  return response.json();
}

function notice(message, error = false) {
  $('#notice').textContent = message;
  $('#notice').className = error ? 'error' : '';
}

function showField(control, show) {
  control.closest('label').hidden = control.disabled = !show;
}

function sourceData() {
  const protocol = f.protocol.value;
  const auth = {login:f.login.value, password:f.password.value};
  if (protocol === 'ssh') {
    auth.port = Number(f.port.value);
    // Preserve the implicit default port in older saved configurations.
    if (auth.port === 22 && editor.original.source.ssh?.port === 0) auth.port = 0;
  }
  else auth.share = f.share.value;
  return {protocol, host:f.host.value, path:f.path.value, [protocol]:auth};
}

function sourcePath(src) {
  return src.ssh ? src.host + ':' + (src.ssh.port || 22) + src.path :
    '//' + src.host + '/' + src.smb.share + (src.path ? '/' + src.path : '');
}

function draft() {
  const weekly = f.frequency.value === 'weekly';
  const scheduled = f.mode.value === 'scheduled';
  const disk = editor.disks.find(d => d.uuid === f.disk.value);
  const existing = f.kind.value === 'existing';
  const folder = existing ? f.existing.value : f.folder.value;
  const saved = f.kind.value === 'saved';
  return {
    Name:f.title.value, Mode:f.mode.value, Source:sourceData(),
    Schedule:scheduled ? {enabled:f.enabled.checked, type:f.frequency.value,
      weekday:weekly ? f.weekday.value : null, time_utc:f.clock.value} : {enabled:false},
    Destination:saved ? editor.original.destination :
      {path:disk && folder ? disk.mountpoint + '/' + folder : '', uuid:f.disk.value},
    SelectExisting:existing
  };
}

function update() {
  if (!editor || !editor.initialSource || editor.saving) return;
  const e = editor;
  const scheduled = f.mode.value === 'scheduled';
  const ssh = f.protocol.value === 'ssh';
  const transition = e.id && e.original.mode !== f.mode.value;
  showField(f.port, ssh);
  showField(f.share, !ssh);
  f.path.required = ssh;
  const old = e.original.source;
  const originalAccount = old.ssh || old.smb;
  const reuse = e.id && old.protocol === f.protocol.value && old.host === f.host.value &&
    originalAccount.login === f.login.value && (!ssh || (old.ssh.port || 22) === Number(f.port.value));
  f.password.required = ssh && !reuse;
  f.password.placeholder = reuse ? 'Оставить прежний' : '';
  f.path.placeholder = ssh ? '/srv/data' : 'Пусто для корня шары';
  $('#timing').hidden = $('#timing').disabled = !scheduled;
  f.weekday.disabled = f.frequency.value !== 'weekly';
  const sameDisk = e.id && f.disk.value === e.original.destination.uuid &&
    e.disks.some(d => d.uuid === f.disk.value && e.original.destination.path.startsWith(d.mountpoint + '/'));
  const saved = f.kind.querySelector('[value=saved]');
  if (saved) saved.disabled = !sameDisk || !!transition;
  f.kind.querySelector('[value=existing]').disabled = scheduled;
  if (f.kind.selectedOptions[0]?.disabled) f.kind.value = 'new';
  showField(f.folder, f.kind.value === 'new');
  showField(f.existing, f.kind.value === 'existing');
  const d = draft();
  const disk = e.disks.find(item => item.uuid === f.disk.value);
  $('#disk-info').textContent = disk ? 'UUID ' + disk.uuid + (disk.in_fstab === false ? ' · Нет записи в fstab' : '') : 'Выберите диск на вкладке «Диски» и смонтируйте его.';
  $('#destination').textContent = d.Destination.path || 'Путь назначения';
  $('#policy').textContent = transition ? 'Для перехода на расписание нужен новый путь. Источник должен остаться прежним.' :
    scheduled ? 'Два поколения. Для нового назначения нужна новая папка.' :
    'Зеркало. При копировании файлы, отсутствующие в источнике, удаляются из назначения.';
  const changedSource = e.id && JSON.stringify(d.Source) !== e.initialSource;
  $('#source-change').textContent = changedSource ? 'Было · ' + sourcePath(e.original.source) + '\nСтало · ' + sourcePath(d.Source) : '';
  const validName = f.title.value.trim() && /^[\p{Script=Latin}\p{Script=Cyrillic}0-9 ._-]+$/u.test(f.title.value);
  f.title.setCustomValidity(validName ? '' : 'Введите название из букв, цифр, пробелов, точек, дефисов и подчёркиваний.');
  const valid = validName &&
    form.checkValidity() && (!transition || !changedSource) && disk && d.Destination.path;
  $('#save').disabled = e.saving || !valid || !e.srcOK || !e.dstOK || JSON.stringify(d) === e.initial;
  $('#preview').disabled = e.saving || e.previewing || e.checking;
  $('#verify').disabled = e.saving || e.verifying || e.checking || !disk || !d.Destination.path;
  $('#delete').disabled = e.saving;
}

function state(side, message, ok) {
  editor[side + 'OK'] = !!ok;
  const line = $('#' + side + '-state');
  line.className = ok == null ? '' : ok ? 'ok' : 'error';
  line.textContent = message;
  update();
}

const failures = {
  authorization:'Ошибка авторизации', denied:'Доступ запрещён', absent:'Каталог не найден',
  not_directory:'Указан не каталог', unreachable:'Сервер недоступен',
  unknown_host_key:'Проверьте ключ SSH', host_key_changed:'Ключ SSH изменился'
};
function showSource(res) {
  $('#entries').replaceChildren();
  if (res.status !== 'ok') {
    const key = res.host_key;
    const hint = key?.remove_command ? ' · ' + key.remove_command : '';
    state('src', (failures[res.status] || res.reason || 'Проверка источника не пройдена') + hint, false);
    return;
  }
  state('src', 'Подключение успешно' + (res.empty ? ' · Каталог пуст' : ''), true);
  for (const entry of res.entries || []) add($('#entries'), 'li', entry.name + (entry.kind === 'dir' ? '/' : ''));
}
function showTarget(report) {
  const reason = report.reasons?.join(' ') || 'Назначение недоступно';
  const message = /PBS datastore|\.chunks/.test(reason) ? 'Путь пересекается с хранилищем PBS. Выберите другой каталог.' : reason;
  state('dst', report.safe ? 'Назначение проверено' : message, report.safe);
}

async function folders() {
  const e = editor;
  const disk = f.disk.value;
  f.existing.replaceChildren(new Option('Выберите папку', ''));
  if (!disk || f.kind.value !== 'existing') return;
  try {
    const response = await fetch('/api/folders?uuid=' + encodeURIComponent(disk));
    if (!response.ok) throw new Error(await response.text());
    const names = await response.json();
    if (editor !== e || f.disk.value !== disk || f.kind.value !== 'existing') return;
    f.existing.options.length = 1;
    for (const name of names) f.existing.add(new Option(name, name));
    if (!names.length) state('dst', 'Нет доступных папок', false);
  } catch (err) {
    if (editor === e && f.disk.value === disk) state('dst', err.message, false);
  }
}

form.oninput = event => {
  if (!editor) return;
  $('#form-error').textContent = '';
  const control = event.target;
  if (control.closest('#src')) {
    editor.srcVersion++;
    $('#entries').replaceChildren();
    state('src', '');
  }
  if (control.closest('#dst') || control === f.mode) {
    editor.dstVersion++;
    state('dst', '');
    if ([f.disk,f.kind,f.mode].includes(control)) folders();
  }
  update();
};

$('#preview').onclick = async () => {
  const e = editor;
  const version = e.srcVersion;
  if (![...$('#src').elements].every(el => el.reportValidity())) return;
  e.previewing = true;
  $('#entries').replaceChildren();
  state('src','Проверяем подключение…');
  const payload = {token:e.token, draft:{Source:sourceData()}};
  try {
    let res = await api('preview',payload);
    if (editor !== e || e.srcVersion !== version) return;
    if (res.status === 'unknown_host_key' && res.host_key) {
      const {address,keys} = res.host_key;
      if (confirm('Новый ключ SSH · ' + address + '\n' + keys.map(k => k.type + ' ' + k.sha256).join('\n') +
        '\nСверьте отпечатки с сервером. Принять ключи?')) {
        res = await api('preview',{...payload,consent:{address,keys}});
      }
    }
    if (editor === e && version === e.srcVersion) showSource(res);
  } catch (err) {
    if (editor === e && version === e.srcVersion) state('src',err.message,false);
  } finally { e.previewing = false; update(); }
};

$('#verify').onclick = async () => {
  const e = editor;
  const version = e.dstVersion;
  e.verifying = true;
  state('dst','Проверяем путь…');
  const {Mode, Destination, SelectExisting} = draft();
  try {
    const report = await api('target',{token:e.token,draft:{Mode,Destination,SelectExisting}});
    if (editor === e && version === e.dstVersion) showTarget(report);
  } catch (err) {
    if (editor === e && version === e.dstVersion) state('dst',err.message,false);
  } finally { e.verifying = false; update(); }
};

function populate(e) {
  const j = e.original;
  const src = j.source;
  const account = src.ssh || src.smb;
  form.reset();
  $('#form-error').textContent = $('#src-state').textContent = $('#dst-state').textContent = '';
  $('#entries').replaceChildren();
  $('#editor-title').textContent = e.id ? 'Настройки задания' : 'Новое задание';
  $('#job-id').textContent = e.id ? '#' + e.id : '';
  $('#save').textContent = e.id ? 'Сохранить' : 'Создать';
  $('#delete').hidden = !e.id;
  f.title.value = j.name;
  f.mode.value = j.mode || 'manual';
  f.mode.disabled = j.mode === 'scheduled';
  f.protocol.value = src.protocol || 'ssh';
  f.host.value = src.host;
  f.login.value = account?.login || '';
  f.password.value = '';
  f.password.placeholder = e.id ? 'Оставить прежний' : '';
  $('#credentials').textContent = e.id ? 'Пустое поле сохраняет пароль при прежних протоколе, адресе, логине и порте.' : '';
  f.path.value = src.path;
  f.port.value = src.ssh?.port || 22;
  f.share.value = src.smb?.share || '';
  f.frequency.value = j.schedule.type || 'daily';
  f.weekday.value = j.schedule.weekday || 'monday';
  f.clock.value = j.schedule.time_utc || '03:00';
  f.enabled.checked = j.mode !== 'scheduled' || j.schedule.enabled;
  f.disk.replaceChildren(new Option('Выберите диск', ''));
  for (const disk of e.disks) {
    const label = [disk.mountpoint,disk.label,disk.partition].filter(Boolean).join(' · ');
    f.disk.add(new Option(label,disk.uuid));
  }
  f.kind.querySelector('[value=saved]')?.remove();
  if (e.id) {
    f.disk.value = j.destination.uuid;
    f.kind.add(new Option('Сохранённый путь','saved'),0);
    f.kind.value = 'saved';
    f.folder.value = j.destination.path.split('/').pop();
  } else f.kind.value = 'new';
  f.existing.replaceChildren();
  e.initialSource = JSON.stringify(sourceData());
  update();
  e.initial = JSON.stringify(draft());
  update();
}

async function openEditor(id = 0) {
  if (editor) return;
  const e = editor = {id,srcVersion:0,dstVersion:0,checking:!!id,disks:[]};
  notice('Открываем форму…');
  try {
    const j = await api('open',{id});
    e.token = j.token;
    e.original = j;
    try {
      const response = await fetch('/api/disks');
      const data = await response.json();
      if (!data.locked) e.disks = data.disks.filter(d => d.mountpoint);
    } catch { e.disks = []; }
    populate(e);
    notice('');
    $('#overview').hidden = true;
    $('#editor').hidden = false;
    f.title.focus();
    if (!id) return;
    state('src','Проверяем подключение…');
    state('dst','Проверяем путь…');
    const result = await api('check',{token:e.token});
    if (editor !== e) return;
    if (!e.srcVersion) showSource({...result.source,entries:null});
    if (!e.dstVersion) showTarget(result.target);
  } catch (err) {
    if (editor !== e) return;
    if ($('#editor').hidden) { editor = null; notice(err.message,true); }
    else $('#form-error').textContent = err.message;
  } finally { e.checking = false; update(); }
}

function leave() {
  editor = null;
  form.reset();
  f.password.value = '';
  $('#entries').replaceChildren();
  $('#editor').hidden = true;
  $('#overview').hidden = false;
  loadJobs();
}

$('#create').onclick = () => openEditor();
$('#cancel').onclick = async () => {
  const e = editor;
  if (e.saving) return;
  leave();
  notice('');
  try {
    const result = await api('cancel',{token:e.token});
    if (!editor && e.id && (result.source.status !== 'ok' || !result.target.safe)) {
      notice('Задание #' + e.id + ' · Проверка сохранённых параметров не пройдена. Изменения отменены.',true);
    }
  } catch (err) { if (!editor) notice(err.message,true); }
};

function saving(value) {
  editor.saving = value;
  for (const el of form.elements) {
    if (el.tagName === "FIELDSET") continue;
    if (value) el.dataset.locked = el.disabled ? '1' : '0';
    el.disabled = value || el.dataset.locked === '1';
  }
  if (!value) update();
}

async function publish(deleting) {
  const e = editor;
  const d = draft();
  if (deleting && !confirm('Удалить задание «' + e.original.name + '» (#' + e.id +
    ')?\nНастройки и история будут удалены. Файлы и монтирования сохранятся.')) return;
  $('#form-error').textContent = '';
  saving(true);
  try {
    for (;;) {
      const result = deleting ? await api('delete',{token:e.token,confirm:true}) :
        await api('save',{token:e.token,draft:d});
      if (result.source) { showSource(result.source); return; }
      if (result.confirm === 'disk') {
        if (d.ConfirmDiskChange || !confirm('Диск заменён.\nСтарый UUID ' + e.original.destination.uuid +
          '\nНовый UUID ' + d.Destination.uuid + '\nПри следующем запуске зеркало удалит из назначения файлы, которых нет в источнике. Использовать новый диск?')) return;
        d.ConfirmDiskChange = true;
        continue;
      }
      if (result.confirm === 'mirror') {
        if (d.ConfirmMirrorRisk || !confirm('Каталог ' + d.Destination.path +
          ' не пуст. Будет создано зеркало. Изменённые файлы будут обновлены. Файлы, отсутствующие в источнике, будут удалены из назначения. Продолжить?')) return;
        d.ConfirmMirrorRisk = true;
        continue;
      }
      saving(false);
      leave();
      notice(result.warning || (deleting ? 'Задание удалено. Файлы и монтирования сохранены.' :
        e.id ? 'Изменения сохранены.' : 'Задание создано.'),!!result.warning);
      return;
    }
  } catch (err) { $('#form-error').textContent = err.message; }
  finally { if (editor === e) saving(false); }
}

form.onsubmit = event => {
  event.preventDefault();
  if (!$('#save').disabled) publish(false);
};
$('#delete').onclick = () => publish(true);

