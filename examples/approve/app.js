// The example's page: session 1's status, its approval, and a send box.
import { post } from '/widgets/client.js';
import '/widgets/status.js';
import '/widgets/approve.js';

const form = document.getElementById('send');
form.addEventListener('submit', async (e) => {
  e.preventDefault();
  const text = form.elements.text.value;
  form.elements.text.value = '';
  try {
    await post('sessions/1/send', { text });
    document.getElementById('error').textContent = '';
  } catch (err) {
    form.elements.text.value = text;
    document.getElementById('error').textContent = err.message;
  }
});
