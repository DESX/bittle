// The example's page: the sessions widget, the status of the one picked,
// and a send box, all through client.js.
import { post, connection } from '/widgets/client.js';
import '/widgets/sessions.js';
import '/widgets/status.js';

const $ = (id) => document.getElementById(id);
const sessions = $('sessions');
const detail = $('detail');
let current = 0; // the picked session's number

function problem(err) { $('error').textContent = err ? err.message || String(err) : ''; }

function show(n) {
  current = n;
  $('status').session = n;
  detail.toggleAttribute('data-none', !n);
}
show(0);
sessions.addEventListener('select', (e) => { problem(null); show(e.detail.n); });

function form(id, fn) {
  $(id).addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      problem(null);
      await fn(e.target.elements);
    } catch (err) {
      problem(err);
    }
  });
}
form('start', async (f) => {
  const s = await post('sessions', { name: f.name.value, folder: f.folder.value });
  f.name.value = '';
  sessions.selected = s.n;
  sessions.refresh();
  show(s.n);
});
form('send', async (f) => {
  const text = f.text.value;
  f.text.value = '';
  try {
    await post(`sessions/${current}/send`, { text });
  } catch (err) {
    f.text.value = text; // the text comes back if the send fails
    throw err;
  }
});

connection(({ state, error }) => {
  const c = $('connection');
  c.dataset.state = state;
  c.textContent = state === 'open' ? 'Live' : state === 'connecting' ? 'Connecting…' : 'Offline' + (error ? ': ' + error : '');
});
