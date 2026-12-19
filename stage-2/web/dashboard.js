(function () {
  'use strict';

  function byTestId(id) {
    return document.querySelector('[data-testid="' + id + '"]');
  }

  var tokenInput = byTestId('dashboard-token');
  var openButton = byTestId('dashboard-open');
  var refreshButton = byTestId('dashboard-refresh');
  var errorBox = byTestId('dashboard-error');
  var ecosystem = byTestId('exposures-ecosystem');
  var rows = byTestId('exposures');
  var fleet = document.getElementById('fleet');
  var status = document.getElementById('status');
  var meta = document.getElementById('meta');
  var empty = document.getElementById('empty');
  var form = document.getElementById('access');

  var SUMMARY = {
    day: 'summary-day',
    open_exposures: 'summary-open-exposures',
    overdue: 'summary-overdue',
    exploited_open: 'summary-exploited-open',
    risk: 'summary-risk'
  };

  // The token lives only in this variable: it is never stored, and it is dropped on any failure.
  var accepted = null;
  var latest = 0;

  function clearFleet() {
    Object.keys(SUMMARY).forEach(function (key) {
      byTestId(SUMMARY[key]).textContent = '';
    });
    rows.textContent = '';
    meta.textContent = '';
    empty.hidden = true;
    fleet.hidden = true;
  }

  function fail(message) {
    accepted = null;
    clearFleet();
    errorBox.textContent = message;
    errorBox.hidden = false;
  }

  function busy(on) {
    openButton.disabled = on;
    refreshButton.disabled = on;
    status.hidden = !on;
  }

  function cell(className, label, testId, text) {
    var el = document.createElement('span');
    el.className = 'cell ' + className;
    el.setAttribute('data-label', label);
    el.setAttribute('data-testid', testId);
    el.textContent = text;
    return el;
  }

  function renderRow(e) {
    var key = e.deployment_id + '/' + e.advisory_id;
    var row = document.createElement('div');
    row.className = 'row';
    row.setAttribute('role', 'listitem');
    row.setAttribute('data-testid', 'exposure-' + key);

    var who = document.createElement('div');
    who.className = 'who';
    var dep = document.createElement('span');
    dep.className = 'dep';
    dep.textContent = e.deployment_id;
    var adv = document.createElement('span');
    adv.className = 'adv';
    adv.textContent = e.advisory_id;
    who.appendChild(dep);
    who.appendChild(adv);
    row.appendChild(who);

    var state = e.exploited ? 'exploited' : (e.overdue ? 'overdue' : 'open');
    row.appendChild(cell('pkg', 'Package', 'exposure-' + key + '-package', e.ecosystem + ' ' + e.package));
    row.appendChild(cell('ver', 'Version', 'exposure-' + key + '-version', e.version));
    row.appendChild(cell('due', 'Fix by day', 'exposure-' + key + '-due', String(e.fix_by)));
    var badge = cell('state state-' + state, 'State', 'exposure-' + key + '-state', state);
    badge.removeAttribute('data-label');
    row.appendChild(badge);
    return row;
  }

  function render(summary, page) {
    Object.keys(SUMMARY).forEach(function (key) {
      byTestId(SUMMARY[key]).textContent = String(summary[key]);
    });
    rows.textContent = '';
    page.exposures.forEach(function (e) {
      rows.appendChild(renderRow(e));
    });
    empty.hidden = page.exposures.length > 0;
    meta.textContent = page.exposures.length === 0 ? '' :
      'Showing ' + page.exposures.length + (page.has_more ? ' (the first 50; more are open)' : '') +
      ' exposure' + (page.exposures.length === 1 ? '' : 's') + '.';
    errorBox.hidden = true;
    errorBox.textContent = '';
    fleet.hidden = false;
  }

  function load(token) {
    var mine = ++latest;
    if (!token) {
      fail('Enter the ops token to open the dashboard.');
      return;
    }
    var headers;
    try {
      headers = new Headers({ Authorization: 'Bearer ' + token });
    } catch (err) {
      fail('This token is not the ops token.');
      return;
    }
    var query = 'limit=50';
    if (ecosystem.value) {
      query += '&ecosystem=' + encodeURIComponent(ecosystem.value);
    }
    busy(true);
    var options = { headers: headers, cache: 'no-store' };
    Promise.all([fetch('/summary', options), fetch('/exposures?' + query, options)])
      .then(function (answers) {
        if (mine !== latest) { return null; }
        var bad = answers.filter(function (a) { return !a.ok; })[0];
        if (bad) {
          fail(bad.status === 401 || bad.status === 403 ?
            'This token is not the ops token.' :
            'The service answered ' + bad.status + '. Try again.');
          return null;
        }
        return Promise.all([answers[0].json(), answers[1].json()]).then(function (bodies) {
          if (mine !== latest) { return; }
          accepted = token;
          render(bodies[0], bodies[1]);
        });
      })
      .catch(function () {
        if (mine === latest) { fail('Could not reach the service.'); }
      })
      .then(function () {
        if (mine === latest) { busy(false); }
      });
  }

  form.addEventListener('submit', function (ev) {
    ev.preventDefault();
    load(tokenInput.value.trim());
  });
  openButton.addEventListener('click', function (ev) {
    ev.preventDefault();
    load(tokenInput.value.trim());
  });
  refreshButton.addEventListener('click', function () {
    load(accepted || tokenInput.value.trim());
  });
  ecosystem.addEventListener('change', function () {
    if (accepted) { load(accepted); }
  });
})();
