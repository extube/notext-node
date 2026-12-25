/*
 * /a2a/{slug} — the page logic, the vanilla port of the bleak-web
 * SvelteKit page (src/routes/a2a/[slug]/+page.svelte + the data layer
 * lib/notext/agentPage.ts + the avatar generator routes/a2a/agentAvatar.ts,
 * owner brief 2026-12-23/24). ZERO dependencies beyond the inlined
 * markdown-it bundle (window.markdownit) — the page contract.
 *
 * TWO states on the ready page:
 *   intro  — the hero card (avatar, greeting, name, description, the
 *            create-agent CTA) + the interaction card with ALL the
 *            question chips;
 *   dialog — the hero card collapses into the compact agent bar and
 *            the interaction card becomes the conversation: the asked
 *            chip rides as the user bubble, the reply arrives after a
 *            >=400ms typing indicator, the remaining chips stay in the
 *            bottom tray; all asked -> the reset button.
 *
 * ZERO free-text input — the user can ask ONLY the four fixed questions
 * (owner round 2026-12-23), every question runs through the agent's
 * public `about` skill: POST /a2a/{slug} message/send with
 * metadata: {skill: 'about', history: [{role, text}...]} — the
 * caller-supplied history makes the turn STATELESS (no message content
 * is persisted server-side; the caller owns the transcript). The reply
 * rides the task: the `about` artifact's text parts first, the last
 * agent-role history message as the fallback. Answers are CACHED
 * in-memory per slug+question (reset re-asks hit the cache — no second
 * RPC), and EVERY turn carries the SEEN_HI_NOTE system prefix (the
 * page's intro block already greets) — the user bubble shows the plain
 * question. Unknown slug -> the not-found card (the shell is served for
 * every slug; the card fetch classifies the failure).
 */
(function () {
  'use strict';

  var SLUG = document.body.getAttribute('data-a2a-slug') || '';
  var DEFAULT_TITLE = 'AI-представитель — notext.me';

  /** The published register flow (owner directive 2026-12-25): the
   * create-agent CTAs land here — an ABSOLUTE notext.me URL, never
   * relative (the page may be served from any host). The wordmark's
   * absolute link lives server-side in the shell. */
  var RECORD_URL = 'https://notext.me/record';

  /* ------------------------------------------------------------------ */
  /* The fixed page data (the Svelte port verbatim)                      */
  /* ------------------------------------------------------------------ */

  /**
   * The FOUR fixed starter questions (owner round 2026-12-23 — the card
   * examples are dropped; the Rust question is gone). The copy language
   * is the page's copy language (RU); every question still runs through
   * the agent's public `about` skill.
   */
  var QUESTIONS = [
    'Над чем ты сейчас работаешь?',
    'Расскажи о главных проектах',
    'Что для тебя важно в общении и работе?',
    'Какие у тебя ключевые навыки и интересы?'
  ];

  /** The minimum typing-indicator duration, ms (owner brief: 400ms). */
  var TYPING_DELAY = 400;

  /**
   * The SYSTEM NOTE (owner round 2026-12-23): EVERY turn carries it —
   * the page's intro block already greets ("Привет! Я AI-представитель"),
   * and the hub's about prompt otherwise forces a self-introduction on
   * every message/send; metadata.history cannot carry system roles
   * (unknown roles are dropped server-side), so the note rides at the
   * front of the message text. The user bubble shows the PLAIN question;
   * only the outbound text carries the note.
   */
  var SEEN_HI_NOTE =
    '[Служебное примечание: приветствие и самопредставление уже показаны собеседнику выше, на странице. Не здоровайтесь и не представляйтесь повторно, отвечайте сразу на вопрос по существу.]';

  function outboundText(question) {
    return SEEN_HI_NOTE + '\n\n' + question;
  }

  /** How many transcript turns ride along as stateless history. */
  var MAX_HISTORY_TURNS = 20;

  /** The reply-cache cap (FIFO eviction — the four fixed questions per
   * slug never come close). */
  var REPLY_CACHE_MAX = 100;

  /* ------------------------------------------------------------------ */
  /* Markdown (DESIGN §17.6 port — the authorized sanitized path)        */
  /* ------------------------------------------------------------------ */

  var md = window.markdownit({
    html: false,      // raw HTML renders ESCAPED, never executes
    linkify: true,
    breaks: true,     // a single \n renders as a line break
    typographer: false
  });

  /* §17.6 validateLink override — http/https/mailto + relative ONLY. */
  md.validateLink = function (url) {
    // The destination markdown-it hands over is already normalized
    // (entities decoded; control characters end the destination parse),
    // so the check runs on the real scheme, case-insensitively.
    var str = url.trim().toLowerCase();
    var colon = str.indexOf(':');
    if (colon === -1) return true; // relative URL — no scheme at all
    // A colon after a path/query/fragment boundary or inside the host
    // part (`/x:y`, `?a=b:c`, `user@host:22`) is not a scheme separator.
    if (/[/@?#[\]]/.test(str.slice(0, colon))) return true;
    return /^(https?|mailto):$/.test(str.slice(0, colon + 1));
  };

  /* §17.6 image renderer override — alt text as plain text (a link when
   * the URL is meaningful); NO <img>, no remote fetch, ever. */
  md.renderer.rules.image = function (tokens, idx) {
    var token = tokens[idx];
    var alt = (token && token.content) || '';
    var esc = md.utils.escapeHtml;
    var src = (token && token.attrGet('src')) || '';
    if (src !== '' && md.validateLink(src)) {
      // a meaningful, allowed URL -> the alt text becomes a link to it
      return '<a href="' + esc(src) + '">' + esc(alt) + '</a>';
    }
    return esc(alt);
  };

  /** Render a chat turn's raw markdown source to safe HTML. */
  function renderMarkdown(src) {
    return md.render(src);
  }

  /* ------------------------------------------------------------------ */
  /* The generated pixel-art avatar (agentAvatar.ts port verbatim)       */
  /*                                                                     */
  /* A 12x12 layered pixel-art face with SYMMETRIC 1px eyes and its own  */
  /* #E2DDD5 background rect — FNV-1a 32-bit hash with trait picks by    */
  /* BIT SHIFTS (no PRNG). The same slug renders the same face on every  */
  /* reload; a different slug a different face.                          */
  /* ------------------------------------------------------------------ */

  /** Deterministic string hash (FNV-1a 32-bit). */
  function hashSlug(str) {
    var hash = 2166136261;
    for (var i = 0; i < str.length; i++) {
      hash ^= str.charCodeAt(i);
      hash = Math.imul(hash, 16777619);
    }
    return hash >>> 0;
  }

  // 1. Color Palettes (extracted from reference)
  var SKINS = [
    { main: '#FFCC99', shadow: '#F2B279', mouth: '#E88D72' },
    { main: '#F5C29B', shadow: '#E0A377', mouth: '#D97B66' },
    { main: '#E0A882', shadow: '#C98E67', mouth: '#B86B58' }
  ];

  var HAIR_COLORS = [
    { main: '#5C3824', accent: '#FF4081' }, // Brown
    { main: '#4A4A4A', accent: '#FF4081' }, // Charcoal
    { main: '#8A0E32', accent: '#FFD54F' }, // Burgundy
    { main: '#E64A19', accent: '#26C6DA' }, // Ginger / Orange
    { main: '#2B110E', accent: '#FF6E9C' }, // Dark Espresso
    { main: '#9E9E9E', accent: '#4DD0E1' }, // Silver / Grey
    { main: '#F5A623', accent: '#29B6F6' }  // Blonde
  ];

  var BODY_COLORS = [
    { main: '#E5A93B', accent: '#E0E0E0' }, // Yellow + White tee
    { main: '#E54D42', accent: '#FF8A80' }, // Red striped
    { main: '#37474F', accent: '#9CCC65' }, // Dark jacket + Lime
    { main: '#00BFA5', accent: '#00796B' }, // Teal
    { main: '#FF9800', accent: '#E65100' }, // Orange jacket
    { main: '#AD1457', accent: '#6A1B9A' }, // Magenta
    { main: '#90A4AE', accent: '#CFD8DC' }  // Light Blue-Grey
  ];

  // 2. Hair/Body Templates (12x12, rows 0-5 / 9-11)
  var HAIR_STYLES = [
    // Short crop (Top-left)
    [
      '..HHHHHHHH..',
      '.HHHHHHHHHH.',
      '.HH......HH.',
      '.H........H.',
      '............',
      '............'
    ],
    // Medium bob (Top-2)
    [
      '...HHHHHH...',
      '..HHHHHHHH..',
      '.HH......HH.',
      '.H........H.',
      '.HH......HH.',
      '..HH....HH..'
    ],
    // Pigtails with ties (Top-4)
    [
      '...HHHHHH...',
      '..HHHHHHHH..',
      '..H......H..',
      '............',
      '.hH......Hh.',
      'HH........HH'
    ],
    // Curly volume (Mid-left)
    [
      '...HHhhHH...',
      '.HHHHHHHHHH.',
      'HHH......HHH',
      'HH........HH',
      '.H........H.',
      '............'
    ],
    // Long wavy hair (Mid-4)
    [
      '...HHHHHH...',
      '..HHHHHHHH..',
      '.HH......HH.',
      '.H........H.',
      'HHH......HHH',
      'HH........HH'
    ],
    // Beanie / Hat (Mid-right)
    [
      '...hhhhhh...',
      '..hhhhhhhh..',
      '.hHHHHHHHHh.',
      '.H........H.',
      '.HH......HH.',
      '.HH......HH.'
    ]
  ];

  var BODY_STYLES = [
    // Jacket over undershirt
    ['...BBssBB...', '..BBBbbBBB..', '..BBBbbBBB..'],
    // Crewneck with horizontal stripe
    ['....BssB....', '..BBBBBBBB..', '..BbbbbbbB..'],
    // V-neck / Collar shirt
    ['...bBssBb...', '..BBBBBBBB..', '..BBbBBbBB..'],
    // Open vest
    ['...BBssBB...', '..BBbbbbBB..', '..BBbbbbBB..']
  ];

  // 4. Fixed Base Face (Symmetric 1px eyes at x=4 and x=7)
  var FACE_GRID = [
    '............',
    '............',
    '...SSSSSS...',
    '...SSSSSS...',
    '..SSESSESS..',
    '...SSSSSS...',
    '...SSMMSS...',
    '....SSSS....',
    '.....ss.....',
    '............',
    '............',
    '............'
  ].map(function (row) { return row.split(''); });

  var SIZE = 12;

  /** The raw SVG string (the template verbatim — the only fix over the
   * owner template is the xmlns namespace). */
  function agentAvatarSvg(slug, size, bgColor) {
    size = size || 120;
    bgColor = bgColor || '#E2DDD5';
    var hash = hashSlug(slug.toLowerCase().trim());

    // 3. Deterministically pick traits using bit shifts from the hash
    var skin = SKINS[hash % SKINS.length];
    var hairColor = HAIR_COLORS[(hash >>> 4) % HAIR_COLORS.length];
    var bodyColor = BODY_COLORS[(hash >>> 8) % BODY_COLORS.length];
    var hair = HAIR_STYLES[(hash >>> 12) % HAIR_STYLES.length];
    var body = BODY_STYLES[(hash >>> 16) % BODY_STYLES.length];

    var colorMap = {
      S: skin.main,
      s: skin.shadow,
      E: '#2C221E',
      M: skin.mouth,
      H: hairColor.main,
      h: hairColor.accent,
      B: bodyColor.main,
      b: bodyColor.accent
    };

    var rects = '<rect width="' + SIZE + '" height="' + SIZE + '" fill="' + bgColor + '" />';

    for (var y = 0; y < SIZE; y++) {
      for (var x = 0; x < SIZE; x++) {
        // Layer priority: Hair (top 6 rows) -> Body (bottom 3 rows) -> Base Face
        var pixel = FACE_GRID[y][x];

        if (y < 6 && hair[y][x] !== '.') {
          pixel = hair[y][x];
        }
        if (y >= 9 && body[y - 9][x] !== '.') {
          pixel = body[y - 9][x];
        }

        if (pixel !== '.' && colorMap[pixel]) {
          rects += '<rect x="' + x + '" y="' + y + '" width="1" height="1" fill="' + colorMap[pixel] + '" />';
        }
      }
    }

    return (
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ' + SIZE + ' ' + SIZE + '" ' +
      'width="' + size + '" height="' + size + '" shape-rendering="crispEdges">' + rects + '</svg>'
    );
  }

  /** The data URI for an <img> tag (the page's render path). */
  function agentAvatarUri(slug) {
    return 'data:image/svg+xml,' + encodeURIComponent(agentAvatarSvg(slug));
  }

  /* ------------------------------------------------------------------ */
  /* The reply cache (in-memory, per slug+question — agentPage.ts port)  */
  /* ------------------------------------------------------------------ */

  /** slug + \u0000 + question -> the last successful reply. */
  var replyCache = new Map();

  /** The cache key (a NUL separator — questions cannot contain it). */
  function cacheKey(slug, question) {
    return slug + '\u0000' + question;
  }

  /** Peek the cached reply for a slug+question (null on a miss). */
  function cachedReply(question) {
    var hit = replyCache.get(cacheKey(SLUG, question));
    return hit === undefined ? null : hit;
  }

  /** FIFO-cap the cache after an insert. */
  function trimReplyCache() {
    while (replyCache.size > REPLY_CACHE_MAX) {
      var oldest = replyCache.keys().next().value;
      if (oldest === undefined) break;
      replyCache.delete(oldest);
    }
  }

  /* ------------------------------------------------------------------ */
  /* The card (agentPage.ts port)                                        */
  /* ------------------------------------------------------------------ */

  /**
   * The per-tenant JSON map URL — a RELATIVE same-origin path, form-aware
   * (owner directive 2026-12-25). In the PATH form (notext.me/a2a/{slug}/)
   * the card lives next to the page: /a2a/{slug}/.well-known/agent-card.json.
   * In the SUBDOMAIN form ({slug}.notext.me) the card is looked up at the
   * WELL-KNOWN ROOT /.well-known/agent-card.json — nginx maps that root
   * path to the backend's /a2a/{slug}/.well-known/agent-card.json, and an
   * A2A client that only understands the well-known root (the spec's
   * default discovery) finds the card on the agent's own origin too.
   */
  function cardUrl() {
    if (location.pathname === '/a2a' || location.pathname.indexOf('/a2a/') === 0) {
      return '/a2a/' + encodeURIComponent(SLUG) + '/.well-known/agent-card.json';
    }
    return '/.well-known/agent-card.json';
  }

  /** The card's public `about` skill — by id or name, case-insensitive. */
  function aboutSkill(card) {
    var skills = Array.isArray(card.skills) ? card.skills : [];
    var byId = null;
    var byName = null;
    for (var i = 0; i < skills.length; i++) {
      var s = skills[i];
      if (byId === null && ((s.id || '') + '').toLowerCase() === 'about') byId = s;
      if (byName === null && ((s.name || '') + '').toLowerCase() === 'about') byName = s;
    }
    return byId !== null ? byId : byName;
  }

  /** Minimal shape check: a name + a skills array (loose item shape). */
  function isCard(body) {
    if (typeof body !== 'object' || body === null) return false;
    if (typeof body.name !== 'string' || body.name.trim() === '') return false;
    return Array.isArray(body.skills);
  }

  /**
   * Fetch + validate the per-tenant card; classify the failure.
   * Resolves the card; REJECTS with {kind: 'not-found'|'unavailable'}.
   */
  function fetchAgentCard() {
    return fetch(cardUrl(), { headers: { Accept: 'application/json' } }).then(function (res) {
      if (res.status === 404) throw { kind: 'not-found' };
      if (!res.ok) throw { kind: 'unavailable' };
      return res.json().then(function (body) {
        if (!isCard(body)) throw { kind: 'unavailable' };
        return body;
      });
    });
  }

  /**
   * Reply extraction: the `about` artifact's text parts joined first, the
   * LAST agent-role history message as the fallback. Empty when neither
   * carries text.
   */
  function replyFromTask(task) {
    var artifacts = Array.isArray(task.artifacts) ? task.artifacts : [];
    var artifact = null;
    for (var i = 0; i < artifacts.length; i++) {
      if ((artifacts[i].name || '') === 'about') { artifact = artifacts[i]; break; }
    }
    var fromArtifact = textOf(artifact && artifact.parts ? artifact.parts : []);
    if (fromArtifact !== '') return fromArtifact;
    var history = Array.isArray(task.history) ? task.history : [];
    var agentMessages = history.filter(function (m) { return m.role === 'agent'; });
    var last = agentMessages[agentMessages.length - 1];
    return textOf(last && last.parts ? last.parts : []);
  }

  /** Joined text of an A2A part array (text parts only, trimmed). */
  function textOf(parts) {
    return parts
      .filter(function (p) { return p.kind === 'text'; })
      .map(function (p) { return p.text || ''; })
      .join('')
      .trim();
  }

  /**
   * One dialog turn: `POST /a2a/{slug}` message/send with
   * `metadata.skill = 'about'` and the caller's transcript as
   * `metadata.history` (stateless — the hub persists NO content).
   * Resolves the reply text; throws on JSON-RPC / transport errors.
   * Successful replies are cached per slug+question (a re-ask — e.g.
   * after the page reset — returns the cached reply with NO second RPC).
   */
  function askAbout(question, history) {
    var key = cacheKey(SLUG, question);
    var hit = replyCache.get(key);
    if (hit !== undefined) return Promise.resolve(hit);
    var turns = history.slice(-MAX_HISTORY_TURNS);
    return fetch('/a2a/' + encodeURIComponent(SLUG), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        method: 'message/send',
        params: {
          message: {
            role: 'user',
            metadata: { skill: 'about', history: turns },
            parts: [{ kind: 'text', text: outboundText(question) }]
          }
        }
      })
    }).then(function (res) {
      return res.json().then(function (body) {
        if (body.error !== undefined && body.error !== null) {
          throw new Error(body.error.message || 'rpc error');
        }
        var task = body.result;
        if (task === undefined || task === null) throw new Error('no result');
        var reply = replyFromTask(task);
        if (reply === '') throw new Error('empty reply');
        replyCache.set(key, reply);
        trimReplyCache();
        return reply;
      });
    });
  }

  /* ------------------------------------------------------------------ */
  /* State                                                               */
  /* ------------------------------------------------------------------ */

  var state = {
    phase: 'loading', // 'loading' | 'error' | 'ready'
    errorKind: null,  // 'not-found' | 'unavailable' | 'no-about'
    card: null,
    view: 'intro',    // 'intro' | 'dialog'
    /** The chips, asked ones removed. */
    remaining: [],
    /** Everything asked so far (the reset button replaces the tray). */
    asked: [],
    /** One rendered chat bubble: {role: 'user'|'agent', text}. */
    messages: [],
    typing: false,
    /** The question whose turn is in flight (chips disabled meanwhile). */
    pending: null
  };

  var pageEl = document.querySelector('.page');
  var sheetEl = document.querySelector('.sheet');
  var cardsEl = null;
  var feedEl = null;
  var typingRowEl = null;

  /* ------------------------------------------------------------------ */
  /* HTML helpers                                                        */
  /* ------------------------------------------------------------------ */

  function esc(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  /* Inline SVG icons — the Svelte markup verbatim. */
  var ICON_CTA = '<svg class="cta-icon" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" /><circle cx="9" cy="7" r="4" /><line x1="19" y1="8" x2="19" y2="14" /><line x1="22" y1="11" x2="16" y2="11" /></svg>';
  var ICON_CHEVRON = '<svg class="talk-chevron" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="6 9 12 15 18 9" /></svg>';
  var ICON_PRIVACY = '<svg class="privacy-icon" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="11" width="18" height="11" rx="2" ry="2" /><path d="M7 11V7a5 5 0 0 1 10 0v4" /></svg>';
  var ICON_CHIP_ARROW = '<span class="chip-arrow" aria-hidden="true"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6" /></svg></span>';
  var CHIP_ICONS = [
    // speech bubble icon
    '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 11.5a8.38 8.38 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.38 8.38 0 0 1-3.8-.9L3 21l1.9-5.7a8.38 8.38 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.38 8.38 0 0 1 3.8-.9h.5a8.48 8.48 0 0 1 8 8v.5z" /></svg>',
    // document icon
    '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" /><polyline points="14 2 14 8 20 8" /><line x1="16" y1="13" x2="8" y2="13" /><line x1="16" y1="17" x2="8" y2="17" /></svg>',
    // person icon
    '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2" /><circle cx="12" cy="7" r="4" /></svg>',
    // link icon
    '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71" /><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71" /></svg>'
  ];

  function avatarImg() {
    return '<img class="pixel-avatar" src="' + esc(agentAvatarUri(SLUG)) + '" alt="" loading="lazy" />';
  }

  /* ------------------------------------------------------------------ */
  /* Rendering                                                           */
  /* ------------------------------------------------------------------ */

  function loadingHtml() {
    return '<div class="state-block" aria-live="polite"><div class="mini-card loading-card">' +
      '<span class="spinner" aria-hidden="true"></span>' +
      '<p class="loading-text">Загружаем карточку агента…</p>' +
      '</div></div>';
  }

  function errorHtml() {
    var kind = state.errorKind;
    var title = kind === 'not-found' ? 'Агент не найден'
      : kind === 'no-about' ? 'Диалог недоступен'
        : 'Не удалось загрузить';
    var text = kind === 'not-found' ? 'Такого агента нет на хабе — проверьте адрес.'
      : kind === 'no-about' ? 'У этого агента нет публичного навыка «about» — задать вопросы нельзя.'
        : 'Карточка агента не отвечает. Проверьте соединение.';
    return '<div class="state-block" aria-live="polite"><div class="mini-card error-card">' +
      '<h1 class="error-title">' + esc(title) + '</h1>' +
      '<p class="error-text">' + esc(text) + '</p>' +
      '<button class="cta cta-secondary" type="button" data-action="retry">Попробовать снова</button>' +
      '</div></div>';
  }

  function introHtml() {
    var card = state.card;
    var desc = card.description
      ? '<p class="agent-desc">' + esc(card.description) + '</p>'
      : '';
    var chips = QUESTIONS.map(function (q, i) {
      return '<button class="chip chip-full" type="button" data-action="ask" data-q="' + esc(q) + '">' +
        '<span class="chip-icon" aria-hidden="true">' + CHIP_ICONS[i] + '</span>' +
        '<span class="chip-label">' + esc(q) + '</span>' +
        '</button>';
    }).join('');
    return (
      '<section class="mini-card hero-card" aria-label="О агенте">' +
      '<span class="avatar avatar-lg">' + avatarImg() + '</span>' +
      '<p class="greet">Привет! Я AI-представитель</p>' +
      '<h1 class="agent-name">' + esc(card.name) + '</h1>' +
      desc +
      '<a class="cta cta-primary" href="' + RECORD_URL + '">' + ICON_CTA + 'Создать своего агента</a>' +
      '</section>' +
      '<section class="mini-card talk-card" aria-label="Поговорить с агентом">' +
      '<div class="talk-head">' +
      '<h2 class="talk-title"><span class="talk-muted">Поговорить с&nbsp;</span>' +
      '<span class="talk-name">' + esc(card.name) + '</span>' + ICON_CHEVRON + '</h2>' +
      '</div>' +
      '<div class="chip-stack">' + chips + '</div>' +
      '</section>' +
      '<p class="privacy-note">' + ICON_PRIVACY +
      'Диалог не сохраняется: сообщения не записываются на сервер.' +
      '</p>'
    );
  }

  function dialogHtml() {
    var card = state.card;
    return (
      '<section class="mini-card agent-bar" aria-label="Агент">' +
      '<button class="bar-left" type="button" data-action="reset" title="Начать сначала">' +
      '<span class="avatar avatar-bar">' + avatarImg() + '</span>' +
      '<span class="bar-names">' +
      '<span class="bar-name">' + esc(card.name) + '</span>' +
      '<span class="bar-sub">AI-представитель</span>' +
      '</span>' +
      '</button>' +
      '<a class="cta cta-compact" href="' + RECORD_URL + '">Создать агента</a>' +
      '</section>' +
      '<section class="mini-card chat-card" aria-label="Диалог с агентом">' +
      '<div class="feed" aria-live="polite"></div>' +
      '<div class="tray"></div>' +
      '</section>'
    );
  }

  function trayHtml() {
    if (state.remaining.length > 0) {
      var chips = state.remaining.map(function (q) {
        return '<button class="chip chip-rest" type="button" data-action="ask" data-q="' + esc(q) + '"' +
          (state.pending !== null ? ' disabled' : '') + '>' +
          '<span class="chip-label">' + esc(q) + '</span>' +
          ICON_CHIP_ARROW +
          '</button>';
      }).join('');
      return '<p class="tray-label">Продолжить диалог:</p>' +
        '<div class="chip-stack chip-tray">' + chips + '</div>';
    }
    return '<button class="reset-btn" type="button" data-action="reset">Начать диалог заново</button>';
  }

  function readyFooterHtml() {
    return '<footer class="foot">JSON-карта агента: ' +
      '<a class="foot-link" href="' + esc(cardUrl()) + '">.well-known/agent-card.json</a>' +
      '</footer>';
  }

  /** The phase-level render: loading / error / the ready shell. */
  function renderPhase() {
    pageEl.classList.toggle(
      'dialog-view',
      state.phase === 'ready' && state.view === 'dialog'
    );
    if (state.phase === 'loading') {
      sheetEl.innerHTML = loadingHtml();
      return;
    }
    if (state.phase === 'error') {
      sheetEl.innerHTML = errorHtml();
      return;
    }
    sheetEl.innerHTML = '<div class="cards"></div>' + readyFooterHtml();
    cardsEl = sheetEl.querySelector('.cards');
    renderView();
  }

  /** The view-level render (intro vs dialog) inside the ready shell. */
  function renderView() {
    if (state.phase !== 'ready' || cardsEl === null) return;
    pageEl.classList.toggle('dialog-view', state.view === 'dialog');
    if (state.view === 'intro') {
      cardsEl.innerHTML = introHtml();
      feedEl = null;
    } else {
      cardsEl.innerHTML = dialogHtml();
      feedEl = cardsEl.querySelector('.feed');
      renderTray();
    }
  }

  /** The chips tray (remaining chips or the reset button). */
  function renderTray() {
    if (feedEl === null) return;
    var tray = cardsEl.querySelector('.tray');
    if (tray !== null) tray.innerHTML = trayHtml();
  }

  /** Auto-scroll the feed on every new bubble / typing indicator. */
  function scrollFeed() {
    if (state.view === 'dialog' && feedEl !== null) {
      feedEl.scrollTop = feedEl.scrollHeight;
    }
  }

  /**
   * Append one chat bubble. User rows take PLAIN text (textContent);
   * agent rows take the rendered markdown HTML (the authorized
   * sanitized renderMarkdown path).
   */
  function appendBubble(role, content) {
    var row = document.createElement('div');
    row.className = 'row row-' + role;
    var bubble = document.createElement('div');
    bubble.className = 'bubble bubble-' + role;
    if (role === 'user') {
      bubble.textContent = content;
    } else {
      bubble.innerHTML = content;
    }
    row.appendChild(bubble);
    feedEl.appendChild(row);
    scrollFeed();
  }

  function showTyping() {
    state.typing = true;
    typingRowEl = document.createElement('div');
    typingRowEl.className = 'row row-agent';
    typingRowEl.innerHTML =
      '<div class="bubble bubble-agent typing-bubble" aria-label="Агент печатает">' +
      '<span class="dot"></span><span class="dot"></span><span class="dot"></span>' +
      '</div>';
    feedEl.appendChild(typingRowEl);
    scrollFeed();
  }

  function hideTyping() {
    state.typing = false;
    if (typingRowEl !== null && typingRowEl.parentNode !== null) {
      typingRowEl.parentNode.removeChild(typingRowEl);
    }
    typingRowEl = null;
  }

  /* ------------------------------------------------------------------ */
  /* Actions (the Svelte port verbatim)                                  */
  /* ------------------------------------------------------------------ */

  /** Load + validate the card, then show the ready page. */
  function load() {
    state.phase = 'loading';
    state.errorKind = null;
    state.card = null;
    state.view = 'intro';
    document.title = DEFAULT_TITLE;
    renderPhase();
    fetchAgentCard().then(function (card) {
      if (aboutSkill(card) === null) throw { kind: 'no-about' };
      state.card = card;
      state.remaining = QUESTIONS.slice();
      state.asked = [];
      state.messages = [];
      state.view = 'intro';
      state.phase = 'ready';
      document.title = card.name + ' — notext.me';
      renderPhase();
    }).catch(function (err) {
      var kind = err && err.kind ? err.kind : 'unavailable';
      state.errorKind = kind;
      state.card = null;
      state.phase = 'error';
      document.title = DEFAULT_TITLE;
      renderPhase();
    });
  }

  /**
   * Ask one chip: mark asked, ride the user bubble, then the reply.
   * A CACHED question (re-ask after reset) answers instantly — no
   * typing indicator, no second RPC. Fresh turns show the >=400ms
   * typing indicator. EVERY turn's outbound text carries the
   * SEEN_HI_NOTE system prefix, while the user bubble shows the plain
   * question. On failure the chip returns to the tray (retry) with an
   * inline error bubble.
   */
  function ask(question) {
    if (state.pending !== null || state.remaining.indexOf(question) === -1) return;
    state.pending = question;
    if (state.view !== 'dialog') {
      state.view = 'dialog';
      renderView();
    }
    state.remaining = state.remaining.filter(function (q) { return q !== question; });
    state.asked = state.asked.concat([question]);
    state.messages = state.messages.concat([{ role: 'user', text: question }]);
    appendBubble('user', question);
    renderTray();
    var cached = cachedReply(question);
    if (cached !== null) {
      state.messages = state.messages.concat([{ role: 'agent', text: cached }]);
      appendBubble('agent', renderMarkdown(cached));
      state.pending = null;
      renderTray();
      return;
    }
    showTyping();
    var history = state.messages
      .filter(function (m) { return m.text !== question; })
      .map(function (m) { return { role: m.role, text: m.text }; });
    var startedAt = Date.now();
    askAbout(question, history).then(function (reply) {
      // the typing indicator stays up for AT LEAST the brief 400ms
      var elapsed = Date.now() - startedAt;
      var finish = function () {
        hideTyping();
        state.messages = state.messages.concat([{ role: 'agent', text: reply }]);
        appendBubble('agent', renderMarkdown(reply));
        state.pending = null;
        renderTray();
      };
      if (elapsed < TYPING_DELAY) {
        setTimeout(finish, TYPING_DELAY - elapsed);
      } else {
        finish();
      }
    }).catch(function () {
      hideTyping();
      // the chip returns to the tray so the question can be retried
      state.remaining = state.remaining.concat([question]);
      state.asked = state.asked.filter(function (q) { return q !== question; });
      var errorText = 'Не удалось получить ответ. Попробуйте ещё раз.';
      state.messages = state.messages.concat([{ role: 'agent', text: errorText }]);
      appendBubble('agent', renderMarkdown(errorText));
      state.pending = null;
      renderTray();
    });
  }

  /** Back to the intro: the transcript and the asked marks clear. */
  function reset() {
    state.view = 'intro';
    state.messages = [];
    state.asked = [];
    state.remaining = QUESTIONS.slice();
    renderView();
  }

  /* ------------------------------------------------------------------ */
  /* Events (delegation — re-rendered nodes need no rebinding)           */
  /* ------------------------------------------------------------------ */

  sheetEl.addEventListener('click', function (e) {
    var el = e.target ? e.target.closest('[data-action]') : null;
    if (el === null) return;
    var action = el.getAttribute('data-action');
    if (action === 'ask') {
      if (el.disabled) return;
      ask(el.getAttribute('data-q'));
    } else if (action === 'reset') {
      reset();
    } else if (action === 'retry') {
      load();
    }
  });

  /* Start: the server pre-rendered the loading state — load() re-runs
   * it and then drives the card fetch (the exact SPA data flow). */
  load();
})();
