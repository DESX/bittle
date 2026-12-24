// Bittle's page: it only puts the widgets together. The picked session is
// in the address, as ?session=N, and goes to every widget that shows one.
import { subscribe, connection } from '/widgets/client.js';
import '/widgets/table.js';
import '/widgets/status.js';
import '/widgets/chat.js';
import '/widgets/compose.js';
import '/widgets/approve.js';
import '/widgets/settings.js';
import '/widgets/new-session.js';
import '/widgets/connections.js';
import '/widgets/frame.js';
import '/widgets/tunnels.js';

const $ = (id) => document.getElementById(id);
const table = $('sessions');

function show(n) {
  if (!n) return;
  for (const id of ['status', 'approve', 'chat', 'compose']) $(id).session = n;
  $('own').setAttribute('session', String(n));
  $('own-title').textContent = `Session ${n}'s settings`;
  $('own-box').hidden = false;
  $('detail').removeAttribute('data-none');
  table.selected = String(n);
  history.replaceState(null, '', '?session=' + n);
}
show(Number(new URLSearchParams(location.search).get('session')));

table.addEventListener('select', (e) => show(Number(e.detail.row.cells.n)));
$('new').addEventListener('started', (e) => {
  $('new-box').open = false;
  table.refresh();
  show(e.detail.n);
});

// The table follows the events, at most a few times a second.
let soon = 0;
subscribe((e) => {
  if (e.kind !== 'state' && e.kind !== 'reset' && !e.kind?.startsWith('web_')) return;
  if (!soon) soon = setTimeout(() => { soon = 0; table.refresh(); }, 150);
});
connection(({ state, error }) => {
  const c = $('connection');
  c.dataset.state = state;
  c.textContent = state === 'open' ? 'Live' : state === 'connecting' ? 'Connecting…' : 'Offline' + (error ? ': ' + error : '');
});
