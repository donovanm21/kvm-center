package main

import (
	"html/template"

	"kvm-center/internal/novnc"
)

// noVNC console HTML served by /api/console/<host>/<vm>. Mirrors the
// agent's original page but points its WebSocket URL at the server's
// /api/console-ws proxy so the whole session rides the HTTPS origin
// (and the operator's session cookie). Styling and layout are
// intentionally kept in lockstep with the agent page so the v5.0.3 →
// v5.0.4 upgrade is visually invisible to operators.

var serverConsoleTmpl = template.Must(template.New("server-console").Parse(serverConsoleHTML))

const serverConsoleHTML = `<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<title>{{.VMName}} — console</title>
<style>
  html, body { margin: 0; height: 100%; background: #0B0E13; color: #C9D1D9; font-family: -apple-system, BlinkMacSystemFont, 'Inter', 'Segoe UI', Roboto, sans-serif; font-size: 13px; }
  /* overflow: auto so the operator can scroll when the guest framebuffer
     doesn't respond to RFB resize (common on installer boot screens —
     Ubuntu's subiquity TUI is fixed-size and runs off the bottom
     without this, hiding the [Done] row). */
  #screen { width: 100vw; height: 100vh; background: #000; overflow: auto; position: relative; }
  /* Force the noVNC canvas to respect the container — some VM guests
     emit a framebuffer larger than the browser viewport (Ubuntu
     installer at 1920×1080 on a 1366 laptop), and without this the
     canvas paints at native size and the bottom of the guest is
     clipped beneath the viewport. */
  #screen canvas { max-width: 100% !important; max-height: 100% !important; height: auto !important; display: block; }
  #fit-btn { position: fixed; right: 12px; bottom: 12px; z-index: 20; padding: 6px 10px; font-size: 11px; font-family: inherit; background: rgba(15,18,25,0.88); color: #C9D1D9; border: 1px solid #30363D; border-radius: 4px; cursor: pointer; opacity: 0; transition: opacity 0.15s; }
  #screen:hover ~ #fit-btn, #fit-btn:hover { opacity: 1; }
  #overlay { position: fixed; inset: 0; display: flex; align-items: center; justify-content: center; flex-direction: column; background: rgba(11,14,19,0.92); z-index: 10; text-align: center; padding: 24px; }
  #overlay h1 { margin: 0 0 8px 0; font-size: 17px; color: #F0F6FC; font-weight: 600; }
  #overlay p { margin: 0; max-width: 520px; color: #8B949E; line-height: 1.55; }
  #overlay .status { margin-top: 14px; font-size: 11px; color: #6E7681; text-transform: uppercase; letter-spacing: 0.08em; }
  #overlay .err { margin-top: 14px; color: #F85149; font-family: 'SF Mono', monospace; font-size: 11px; white-space: pre-wrap; word-break: break-word; }
  #overlay form { display: none; margin-top: 18px; gap: 8px; align-items: center; }
  #overlay form.visible { display: flex; }
  #overlay input { padding: 6px 10px; font: inherit; background: #161B22; color: #F0F6FC; border: 1px solid #30363D; border-radius: 4px; }
  #overlay button { padding: 6px 12px; font: inherit; background: #E3571E; color: #fff; border: 0; border-radius: 4px; cursor: pointer; }
  #overlay .spin { display: inline-block; width: 8px; height: 8px; background: #E3571E; border-radius: 50%; margin-right: 8px; animation: p 1s ease-in-out infinite; }
  @keyframes p { 50% { opacity: 0.3; } }
</style>
</head>
<body>
<div id="screen"></div>
<button id="fit-btn" type="button" title="Re-fit VM display to window">Fit to window</button>
<div id="overlay">
  <h1>{{.VMName}}</h1>
  <p>Connecting through the kvm-center server. If sharing this URL doesn't give someone else access, it's working: every request re-validates your session.</p>
  <div class="status"><span class="spin"></span><span id="status-text">connecting…</span></div>
  <form id="password-form">
    <label for="password">VNC password</label>
    <input id="password" type="password" autocomplete="off" required>
    <button type="submit">Connect</button>
  </form>
  <div class="err" id="err" role="alert"></div>
</div>
<script type="module">
  // Dynamic import + try/catch so a failed load surfaces as a readable
  // overlay error instead of a silent blank screen.
  let RFB;
  try {
    const mod = await import('` + novnc.Script + `');
    RFB = mod.default;
  } catch (err) {
    document.getElementById('status-text').textContent = 'noVNC load failed';
    document.getElementById('err').textContent = String(err);
    throw err;
  }

  const VMNAME = {{.VMName}};
  const HOST = {{.HostID}};
  const status = document.getElementById('status-text');
  const overlay = document.getElementById('overlay');
  const errBox = document.getElementById('err');
  const form = document.getElementById('password-form');
  const passwordBox = document.getElementById('password');
  let password; // of this VM's display, once the operator has given it
  let rfb = null;
  let attempts = 0;
  const MAX_ATTEMPTS = 5;

  function wsURL() {
    // Same-origin WSS URL — the session cookie rides along automatically.
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    return proto + '//' + location.host +
      '/api/console-ws/' + encodeURIComponent(HOST) + '/' + encodeURIComponent(VMNAME);
  }

  function connect() {
    overlay.style.display = 'flex';
    status.textContent = attempts === 0 ? 'connecting…' : 'reconnecting (' + (attempts+1) + '/' + MAX_ATTEMPTS + ')…';
    if (attempts > 0) errBox.textContent = '';
    try {
      // An empty password would count as an answer: noVNC asks only
      // when there is none.
      rfb = new RFB(document.getElementById('screen'), wsURL(), password === undefined ? {} : { credentials: { password } });
    } catch (err) {
      errBox.textContent = String(err);
      return;
    }
    rfb.viewOnly = false;
    // clipViewport+scaleViewport: scale the framebuffer to fit the
    // container while preserving aspect ratio. Without clipViewport,
    // noVNC can render the canvas at native resolution regardless of
    // container size, leaving the bottom of taller guest displays off
    // screen when resizeSession doesn't take effect.
    rfb.clipViewport = true;
    rfb.scaleViewport = true;
    rfb.resizeSession = true;
    rfb.showDotCursor = true;
    let refused = false;
    rfb.addEventListener('connect', () => {
      attempts = 0;
      errBox.textContent = '';
      overlay.style.display = 'none';
    });
    rfb.addEventListener('disconnect', (ev) => {
      form.classList.remove('visible');
      if (refused) {
        attempts = 0;
        connect(); // asks again
      } else if (attempts < MAX_ATTEMPTS) {
        attempts++;
        setTimeout(connect, 800);
      } else {
        status.textContent = 'disconnected';
        errBox.textContent = ev?.detail?.reason || 'session closed — check that your kvm-center session is still active, then reload.';
      }
    });
    rfb.addEventListener('credentialsrequired', () => {
      overlay.style.display = 'flex';
      status.textContent = 'this VM asks for its VNC password';
      form.classList.add('visible');
      passwordBox.focus();
    });
    rfb.addEventListener('securityfailure', (ev) => {
      // Without a password there is nothing to ask for again.
      refused = password !== undefined;
      password = undefined;
      errBox.textContent = 'The VM refused the connection: ' + (ev.detail?.reason || 'wrong VNC password?');
    });
  }
  form.addEventListener('submit', (ev) => {
    ev.preventDefault();
    password = passwordBox.value;
    passwordBox.value = '';
    form.classList.remove('visible');
    status.textContent = 'connecting…';
    errBox.textContent = '';
    rfb.sendCredentials({ password });
  });
  // Re-fit the framebuffer on window resize — scaleViewport's
  // initial calc happens once at connect. Without this, resizing
  // the window leaves the canvas at the original size and the
  // guest's bottom rows can fall out of view.
  const refit = () => {
    if (!rfb) return;
    rfb.scaleViewport = false;
    rfb.scaleViewport = true;
  };
  window.addEventListener('resize', refit);
  document.getElementById('fit-btn').addEventListener('click', refit);
  connect();
</script>
</body>
</html>
`
