/* Link Monitor — the client for /api: one request function, the offline banner
   it raises when the app stops answering, and the .msg box that shows what came
   back.

   Every sentence this file displays was worded by the server. The two it owns
   are about the page's own inability to reach it. */

(function () {
  'use strict';

  var LM = window.LM;
  var $ = LM.$;
  var el = LM.el;
  var clear = LM.clear;
  var setTone = LM.setTone;

  var OFFLINE_TEXT = 'Приложение не отвечает — проверьте, запущено ли оно. ' +
    'Всё, что показано ниже, могло устареть.';

  function ApiError(message) {
    this.name = 'ApiError';
    this.message = message;
  }
  ApiError.prototype = Object.create(Error.prototype);

  /* The API wants the per-run token on every request. The program opens this
     page at /#t=<token>: a fragment is never sent to a server, so only this
     script sees it. It is read once, kept in memory and in sessionStorage (so a
     reload of the window still has it), and the fragment is taken off the
     address at once so it is not left in the address bar or in history. Any
     other fragment — the tab name — is put back. */
  var TOKEN_KEY = 'lm-token';
  var token = '';

  function takeToken() {
    var rest = [];
    try {
      location.hash.replace(/^#/, '').split('&').forEach(function (part) {
        if (part.indexOf('t=') === 0) { token = part.slice(2); }
        else if (part) { rest.push(part); }
      });
    } catch (e) { /* no location to read: the stored one, if any, is used */ }
    try {
      if (token) { sessionStorage.setItem(TOKEN_KEY, token); }
      else { token = sessionStorage.getItem(TOKEN_KEY) || ''; }
    } catch (e) { /* storage may be refused; the in-memory copy still works */ }
    try {
      if (location.hash.indexOf('t=') >= 0) {
        history.replaceState(null, '', location.pathname + location.search +
          (rest.length ? '#' + rest.join('&') : ''));
      }
    } catch (e) { /* file:// and friends may refuse */ }
  }
  takeToken();

  // fetch() with the token header added; every request to /api goes through it.
  function apiFetch(path, opts) {
    opts = opts || {};
    var headers = new Headers(opts.headers || {});
    if (token) { headers.set('X-LinkMonitor-Token', token); }
    opts.headers = headers;
    return fetch(path, opts);
  }

  // EventSource cannot set a header, so the stream carries the token in its URL.
  function eventsURL(path) {
    return token ? path + '?token=' + encodeURIComponent(token) : path;
  }

  var offline = false;

  function setOffline(state, text) {
    if (state === offline) { return; }
    offline = state;
    var banner = $('offline-banner');
    if (!banner) { return; }
    banner.hidden = !state;
    if (state) { $('offline-text').textContent = text || OFFLINE_TEXT; }
  }

  function api(method, path, body) {
    var opts = { method: method, headers: {} };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    return apiFetch(path, opts).then(function (res) {
      setOffline(false);
      return res.text().then(function (text) {
        var data = null;
        if (text) {
          try { data = JSON.parse(text); } catch (e) { data = null; }
        }
        if (!res.ok) {
          throw new ApiError(
            data && data.message
              ? data.message
              : 'Приложение ответило ошибкой ' + res.status + '.'
          );
        }
        return data;
      });
    }, function () {
      setOffline(true);
      throw new ApiError('Приложение не отвечает — запрос не дошёл.');
    });
  }

  function errText(err) {
    return err && err.message ? err.message : 'Не удалось выполнить запрос.';
  }

  // Fills one of the .msg boxes with a result the server worded itself.
  function showMsg(node, text, toneName) {
    if (!node) { return; }
    clear(node);
    setTone(node, toneName || 'off');
    node.appendChild(el('span', null, text));
    node.hidden = false;
  }

  LM.api = api;
  LM.fetch = apiFetch;
  LM.eventsURL = eventsURL;
  LM.errText = errText;
  LM.showMsg = showMsg;
  // The live stream in app.js clears and raises the same banner this file owns.
  LM.setOffline = setOffline;
}());
