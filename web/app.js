const el = id => document.getElementById(id);
const clock = new Intl.DateTimeFormat('id-ID', { timeStyle: 'medium' });
const date = new Intl.DateTimeFormat('id-ID', { dateStyle: 'medium' });
let selected, latest, etag, pending, mode = 'trace';

async function inspect() {
  pending?.abort();
  pending = new AbortController();
  const {signal} = pending;
  el('data').textContent = '';
  try {
    const response = await fetch(`/jobs/${selected}/${mode}`, {signal});
    if (!response.ok) throw Error('Struk tidak tersedia.');
    const text = await response.text();
    if (signal.aborted) return;
    el('data').textContent = (response.headers.has('X-Preview-Limit') ? '32 KiB pertama. Unduh RAW untuk data lengkap.\n\n' : '') + (text || 'Tidak ada teks.');
    el('data').scrollTo(0,0);
  } catch (e) { if (!signal.aborted) el('data').textContent = e.message; }
}
function select(job) {
  selected = job?.ID ?? 'sample';
  for (const b of el('jobs').querySelectorAll('button')) b.setAttribute('aria-current', b.dataset.id === selected);
  el('title').textContent = job ? `${job.Source} · ${clock.format(new Date(job.Time))}` : 'Contoh struk';
  el('size').textContent = job ? `${job.Size} byte` : 'Contoh';
  el('receipt').src = `/jobs/${selected}/png`;
  for (const type of ['png','raw']) {
    el(type).href = `/jobs/${selected}/${type}`;
    el(type).download = `${selected}.${type === 'raw' ? 'bin' : type}`;
  }
  document.querySelector('.bench').scrollTo(0,0);
  inspect();
}
function show({jobs, endpoints, paper, testTCP}) {
  jobs ??= [];
  el('width').textContent = `${paper} mm`;
  el('paper').classList.toggle('wide',paper === 80);
  el('connections').textContent = endpoints.join('\n');
  el('test').textContent = testTCP ? 'Uji cetak TCP' : 'Uji pratinjau';
  el('count').textContent = `(${jobs.length})`;
  const follow = selected === undefined || selected === 'sample' || selected === latest;
  latest = jobs[0]?.ID;
  const list = el('jobs');
  const keepFocus = list.contains(document.activeElement);
  list.replaceChildren();
  if (!jobs.length) {
    const note = document.createElement('p');
    note.textContent = 'Belum ada struk. Kirim dari aplikasi kasir atau coba tombol uji cetak.';
    list.append(note);
  }
  for (const job of jobs) {
    const b = document.createElement('button');
    b.dataset.id = job.ID;
    b.onclick = () => select(job);
    const time = document.createElement('time');
    time.dateTime = job.Time;
    time.textContent = clock.format(new Date(job.Time));
    const detail = document.createElement('small');
    detail.textContent = `${date.format(new Date(job.Time))} · ${job.Size} byte`;
    b.append(job.Source,time,detail);
    list.append(b);
  }
  select((!follow && jobs.find(job => job.ID === selected)) || jobs[0]);
  if (keepFocus) list.querySelector('[aria-current=true]')?.focus();
}
function status(message, style) {
  el('status').textContent = message;
  el('status').className = style;
}
async function refresh() {
  try {
    const r = await fetch('/state',{headers: etag ? {'If-None-Match':etag} : {}});
    if (r.status !== 304) {
      if (!r.ok) throw Error();
      show(await r.json());
      etag = r.headers.get('ETag');
    }
    status('Terhubung','online');
    el('test').disabled = false;
  } catch {
    status('Koneksi terputus','error');
    el('test').disabled = true;
    etag = null;
  }
  setTimeout(refresh, 1000);
}
for (const b of el('modes').children) b.onclick = () => {
  for (const other of el('modes').children) other.setAttribute('aria-pressed',other === b);
  mode = b.dataset.mode;
  inspect();
};
el('test').onclick = async () => {
  el('test').disabled = true;
  try {
    const r = await fetch('/sample',{method:'POST',headers:{'X-Thermal':'sample'}});
    if (!r.ok) throw Error(await r.text());
    selected = latest;
  } catch (e) { status(`Gagal: ${e.message}`,'error'); }
};
refresh();
