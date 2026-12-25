/* Salvo landing page. No dependencies.
   1. Counters with rolling digits.
   2. The stage: a replay of one working day.
   3. The cost calculation. */
(function () {
  'use strict';

  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };
  var motion = window.matchMedia('(prefers-reduced-motion: reduce)');
  var still = function () { return motion.matches; };

  /* ---------- 1. Counters ---------- */

  // Shows `text` (digits and a decimal point) as drums. Digits after the point get the accent color.
  function drum(el, text) {
    if (el.dataset.v === text) return;
    el.dataset.v = text;
    var shape = text.replace(/\d/g, '0');
    if (el.dataset.shape !== shape) {
      el.dataset.shape = shape;
      el.textContent = '';
      var sr = document.createElement('span');
      sr.className = 'sr';
      el.appendChild(sr);
      var frac = false;
      for (var i = 0; i < text.length; i++) {
        var cell = document.createElement('span');
        cell.setAttribute('aria-hidden', 'true');
        if (/\d/.test(text[i])) {
          cell.className = frac ? 'd frac' : 'd';
          var strip = document.createElement('span');
          for (var n = 0; n < 10; n++) {
            var digit = document.createElement('i');
            digit.textContent = n;
            strip.appendChild(digit);
          }
          cell.appendChild(strip);
        } else {
          cell.className = 'p';
          cell.textContent = text[i];
          frac = true;
        }
        el.appendChild(cell);
      }
    }
    el.firstChild.textContent = text;
    var cells = $$('.d, .p', el);
    for (var k = 0; k < text.length; k++) {
      if (cells[k].className !== 'p') cells[k].firstChild.style.setProperty('--n', text[k]);
    }
  }

  // Draws the load history of `salvo status` as bars. The source text holds the block characters of the CLI.
  function sparks(root) {
    $$('.spark', root).forEach(function (el) {
      var text = el.textContent;
      el.textContent = '';
      el.setAttribute('aria-hidden', 'true');
      for (var i = 0; i < text.length; i++) {
        var bar = document.createElement('i');
        bar.style.setProperty('--h', '▁▂▃▄▅▆▇█'.indexOf(text[i]) + 1);
        el.appendChild(bar);
      }
    });
  }

  var euro = function (cents) { return (cents / 100).toFixed(2); };

  /* ---------- 2. The stage ---------- */

  var stage = $('#stage');
  if (stage) initStage();

  function initStage() {
    var T0 = 8 * 60, T1 = 19 * 60;          // the track shows 08:00 to 19:00
    var START = 9 * 60 + 11;                // salvo up
    var IDLE = 15 * 60 + 22;                // the last agent stops
    var END = 16 * 60 + 10;                 // the server deletes itself
    var AT = { 1: START, 2: 11 * 60 + 40, 3: 15 * 60 + 52, 4: 16 * 60 + 40 };
    var NAMES = { 1: 'Start', 2: 'Work', 3: 'Idle', 4: 'Off' };
    var SPIN = ['⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'];

    var meter = $('.meter', stage);
    var el = {};
    $$('[data-el]', stage).forEach(function (n) { el[n.dataset.el] = n; });
    var stepButtons = $$('.step', stage);
    var track = $('.track', stage);

    var minute = START;   // the time on the meter
    var step = 0;         // the step on the screen
    var run = 0;          // changes when a replay must stop
    var playing = false;
    var ended = false;
    var STOP = {};

    var two = function (n) { return (n < 10 ? '0' : '') + n; };
    var pct = function (m) { return (Math.min(Math.max(m, T0), T1) - T0) / (T1 - T0) * 100; };

    function setMeter(min, lamp) {
      minute = min;
      var paid = min < START ? 0 : Math.min(7, Math.floor((Math.min(min, END) - START) / 60) + 1);
      var state = lamp || (min < START || min >= END ? 'off' : 'up');
      var label = state;
      if (state === 'up' && min > IDLE) label = 'idle ' + (min - IDLE) + ' min';
      if (state === 'off' && min >= END) label = 'off since 16:10';
      meter.dataset.lamp = state;
      el.state.textContent = label;
      el.clock.textContent = two(Math.floor(min / 60)) + ':' + two(min % 60);
      track.style.setProperty('--w', (min < START ? 0 : pct(Math.min(min, END)) - pct(START)) + '%');
      track.style.setProperty('--x', pct(min) + '%');
      $$('i', el.paid).forEach(function (b, k) { b.classList.toggle('on', k < paid); });
      drum(el.hours, String(paid));
      drum(el.cost, euro(Math.round(paid * 9.5)));
    }

    function mark(n) {
      step = n;
      stepButtons.forEach(function (b) {
        var k = +b.dataset.step;
        b.classList.toggle('done', k < n);
        b.classList.toggle('cur', k === n);
        if (k === n) b.setAttribute('aria-current', 'step'); else b.removeAttribute('aria-current');
      });
    }

    function lines(n) {
      var frag = $('#act-' + n).content.cloneNode(true);
      sparks(frag);
      return frag;
    }

    function show(n) {
      el.screen.textContent = '';
      el.screen.appendChild(lines(n));
      el.screen.scrollTop = 0;
    }

    function setPlay() {
      if (playing) el.play.setAttribute('data-on', ''); else el.play.removeAttribute('data-on');
      el['play-label'].textContent = playing ? 'Pause' : ended ? 'Play again' : 'Play the day';
    }

    function wait(ms, tok) {
      return new Promise(function (ok, no) {
        setTimeout(function () { if (tok === run) ok(); else no(STOP); }, ms);
      });
    }

    // Runs the clock from one time to another.
    function lapse(from, to, ms, tok) {
      return new Promise(function (ok, no) {
        var t0 = performance.now();
        (function frame(t) {
          if (tok !== run) return no(STOP);
          var p = Math.min(1, Math.max(0, (t - t0) / ms));
          var e = p < .5 ? 2 * p * p : 1 - Math.pow(-2 * p + 2, 2) / 2;
          setMeter(Math.round(from + (to - from) * e));
          if (p < 1) requestAnimationFrame(frame); else ok();
        })(t0);
      });
    }

    async function type(span, tok) {
      var text = span.textContent;
      span.textContent = '';
      span.classList.add('typing');
      await wait(320, tok);
      for (var i = 0; i < text.length; i++) {
        span.textContent += text[i];
        await wait(34 + Math.random() * 46, tok);
      }
      await wait(280, tok);
      span.classList.remove('typing');
    }

    // Prints a screen the way the CLI does: the command is typed, the output follows.
    // A line with data-doing first shows as a live line with a spinner.
    async function print(n, tok) {
      el.screen.textContent = '';
      var frag = lines(n);
      var all = $$('.ln', frag);
      all.forEach(function (ln) { ln.hidden = true; });
      el.screen.appendChild(frag);
      for (var i = 0; i < all.length; i++) {
        var ln = all[i];
        var typed = $('[data-type]', ln);
        if (typed) {
          ln.hidden = false;
          await type(typed, tok);
          continue;
        }
        if (ln.dataset.doing) {
          if (ln.dataset.cue === 'server') setMeter(START, 'starting');
          await live(ln, tok);
        }
        if (ln.dataset.cue === 'up') setMeter(START, 'up');
        ln.hidden = false;
      }
    }

    async function live(ln, tok) {
      var row = document.createElement('div');
      row.className = 'ln';
      var spin = document.createElement('b');
      spin.className = 'm acc';
      var secs = document.createElement('span');
      secs.className = 'faint';
      row.appendChild(document.createTextNode(' '));
      row.appendChild(spin);
      row.appendChild(document.createTextNode(' ' + ln.dataset.doing));
      row.appendChild(secs);
      el.screen.insertBefore(row, ln);
      var ms = +ln.dataset.ms, total = +ln.dataset.secs || 0, t0 = performance.now(), f = 0;
      var timer = setInterval(function () {
        spin.textContent = SPIN[f++ % SPIN.length];
        var s = Math.floor((performance.now() - t0) / ms * total);
        secs.textContent = s >= 1 ? '  ' + s + ' s' : '';
      }, 90);
      spin.textContent = SPIN[0];
      try { await wait(ms, tok); } finally { clearInterval(timer); row.remove(); }
    }

    async function play(from) {
      var tok = ++run;
      playing = true;
      ended = false;
      setPlay();
      try {
        if (from <= 1) {
          mark(1);
          setMeter(START - 1, 'off');
          await print(1, tok);
          await wait(1700, tok);
        }
        if (from <= 2) {
          mark(2);
          await lapse(Math.min(minute, AT[2]), AT[2], 1500, tok);
          await print(2, tok);
          await wait(3400, tok);
        }
        if (from <= 3) {
          mark(3);
          await lapse(Math.min(minute, AT[3]), AT[3], 1500, tok);
          await print(3, tok);
          await wait(3600, tok);
        }
        mark(4);
        await lapse(Math.min(minute, END), END, 900, tok);
        await wait(500, tok);
        await print(4, tok);
        await lapse(END, AT[4], 1800, tok);
        playing = false;
        ended = true;
        setPlay();
      } catch (e) {
        if (e !== STOP) throw e;
      }
    }

    function stop() {
      run++;
      playing = false;
      setPlay();
    }

    // Shows the end of a step at once. With motion, the clock runs there.
    function go(n, announce) {
      stop();
      ended = n === 4;
      setPlay();
      mark(n);
      show(n);
      var from = minute, to = AT[n];
      if (still() || from === to) {
        setMeter(to);
      } else {
        lapse(from, to, 700, run).catch(function () {});
      }
      if (announce) {
        var paid = to < START ? 0 : Math.min(7, Math.floor((Math.min(to, END) - START) / 60) + 1);
        el.say.textContent = 'Step ' + n + ' of 4: ' + NAMES[n] + '. The machine dev is ' +
          (n === 4 ? 'off' : n === 3 ? 'up and idle' : 'up') + '. ' + paid + ' paid ' + (paid === 1 ? 'hour' : 'hours') +
          ', ' + euro(Math.round(paid * 9.5)) + ' euros.';
      }
    }

    stepButtons.forEach(function (b) {
      b.addEventListener('click', function () { go(+b.dataset.step, true); });
    });
    el.steps.addEventListener('keydown', function (e) {
      if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
      var i = stepButtons.indexOf(document.activeElement);
      if (i < 0) return;
      var next = stepButtons[i + (e.key === 'ArrowRight' ? 1 : -1)];
      if (next) { e.preventDefault(); next.focus(); next.click(); }
    });
    el.play.addEventListener('click', function () {
      if (playing) stop(); else play(ended || step === 0 ? 1 : step);
    });

    el.steps.hidden = false;
    sparks(stage);

    if (still()) {
      mark(1);
      show(1);
      setMeter(START, 'up');
      setPlay();
      stage.classList.add('ready');
    } else {
      // Start from an empty prompt, and play once when the stage is in view.
      el.screen.textContent = '';
      var prompt = document.createElement('div');
      prompt.className = 'ln cmd';
      prompt.innerHTML = '<span class="pr">$</span> <span class="typing"></span>';
      el.screen.appendChild(prompt);
      setMeter(START - 1, 'off');
      setPlay();
      stage.classList.add('ready');
      if ('IntersectionObserver' in window) {
        var seen = new IntersectionObserver(function (entries) {
          if (!entries[0].isIntersecting) return;
          seen.disconnect();
          if (step === 0 && !playing) play(1);
        }, { threshold: .3 });
        seen.observe(stage);
      } else {
        play(1);
      }
    }
  }

  /* ---------- 3. The cost calculation ---------- */

  var calc = $('#calc');
  if (calc) initCalc();

  function initCalc() {
    var PER_HOUR = 9.5;      // cents: Hetzner, 8 CPUs and 16 GB, without tax
    var VOLUME = 200;        // cents per month: 40 GB
    var ALWAYS = Math.round(730 * PER_HOUR);
    var hours = $('#r-hours'), days = $('#r-days');
    var out = {};
    $$('[data-el]', calc).forEach(function (n) { out[n.dataset.el] = n; });

    // A month of 30 days that starts on a Monday. Work days fill first, then weekends.
    var order = [];
    for (var d = 0; d < 30; d++) if (d % 7 < 5) order.push(d);
    for (d = 0; d < 30; d++) if (d % 7 >= 5) order.push(d);

    [out['g-always'], out['g-salvo']].forEach(function (grid) {
      for (var i = 0; i < 30; i++) grid.appendChild(document.createElement('i'));
    });
    var cells = $$('i', out['g-salvo']);

    function fillOf(input) {
      input.style.setProperty('--p', (input.value - input.min) / (input.max - input.min) * 100 + '%');
    }

    function update() {
      var h = +hours.value, n = +days.value, total = h * n;
      var server = Math.round(total * PER_HOUR);
      var sum = server + VOLUME;
      var diff = ALWAYS - sum;

      out['o-hours'].textContent = h;
      out['o-days'].textContent = n;
      hours.setAttribute('aria-valuetext', h + (h === 1 ? ' hour per day' : ' hours per day'));
      days.setAttribute('aria-valuetext', n + (n === 1 ? ' day per month' : ' days per month'));
      fillOf(hours);
      fillOf(days);

      out['b-hours'].textContent = total;
      out['b-server'].textContent = euro(server);
      drum(out['b-total'], euro(sum));

      var res = out['b-result'];
      res.classList.toggle('more', diff <= 0);
      if (diff > 0) {
        res.innerHTML = '<strong>Up to €\u00a0' + euro(diff) + ' less</strong> with Salvo this month. ' +
          'Hetzner caps the price of a full month, so the difference can be smaller.';
      } else {
        res.innerHTML = '<strong>At least €\u00a0' + euro(-diff) + ' more</strong> with Salvo this month. ' +
          'At this much use, a server that never stops is cheaper. Salvo can make one: <code>salvo new studio --always-on</code>';
      }

      for (var i = 0; i < 30; i++) cells[order[i]].style.setProperty('--h', i < n ? h / 24 : 0);
    }

    hours.addEventListener('input', update);
    days.addEventListener('input', update);
    update();
  }
})();
