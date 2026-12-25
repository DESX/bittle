// PLAYWRIGHT=... CHROMIUM=... node cards/browser.mjs URL
import { createRequire } from 'node:module';
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT);
const b = await chromium.launch({ executablePath: process.env.CHROMIUM });
const p = await b.newPage();
p.setDefaultTimeout(8000);
p.on('console', (m) => console.log('console', m.type(), m.text()));
p.on('pageerror', (e) => console.log('pageerror', e.message));
try {
  await p.goto(process.argv[2]);
  await p.waitForSelector('bittle-new-session select');
  await p.selectOption('bittle-new-session select', 'pirate');
  await p.click('bittle-new-session button:text-is("Start")');
  await p.waitForTimeout(500);
  await p.fill('bittle-compose textarea', 'pin a card');
  await p.press('bittle-compose textarea', 'Enter');
  await p.waitForSelector('x-cards article', { timeout: 40000 });
  console.log('card:', await p.textContent('x-cards'));
  console.log('chat height:', await p.evaluate(() => document.querySelector('bittle-chat').getBoundingClientRect().height));
  console.log('chat:', (await p.innerText('bittle-chat')).slice(0, 300));
} catch (e) { console.log('FAILED', e.message, (await p.innerText('body')).slice(0, 500)); }
await b.close();
