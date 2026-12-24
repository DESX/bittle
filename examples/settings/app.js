// The example's page: the new-session form picks the session it started for
// the status, the send box and its own settings.
import { post, connection, subscribe } from '/widgets/client.js';
import '/widgets/status.js';
import '/widgets/settings.js';
import '/widgets/new-session.js';

const $ = (id) => document.getElementById(id);
let current = 0;

$('new').addEventListener('started', (e) => {
  current = e.detail.n;
  $('detail').removeAttribute('data-none');
  $('session-title').textContent = `Session ${current}: ${e.detail.name || 'no name'}`;
  $('status').session = current;
  $('own').setAttribute('session', String(current));
});

$('send').addEventListener('submit', async (e) => {
  e.preventDefault();
  const box = e.target.elements.text;
  const text = box.value;
  box.value = '';
  try {
    $('error').textContent = '';
    await post(`sessions/${current}/send`, { text });
  } catch (err) {
    box.value = text;
    $('error').textContent = err.message;
  }
});

subscribe(() => {}); // keeps the event stream open, for the status widget and the connection line
connection(({ state, error }) => {
  const c = $('connection');
  c.dataset.state = state;
  c.textContent = state === 'open' ? 'Live' : state === 'connecting' ? 'Connecting…' : 'Offline' + (error ? ': ' + error : '');
});
