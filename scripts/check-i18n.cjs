#!/usr/bin/env node
'use strict';

const fs = require('fs');
const path = require('path');
const vm = require('vm');

const rootDir = path.resolve(__dirname, '..');
const webDir = path.join(rootDir, 'source', 'web');
const hasCJK = /[\u4e00-\u9fff]/;

function loadDict(filePath, globalKey) {
  const code = fs.readFileSync(filePath, 'utf8');
  const sandbox = { window: {} };
  vm.runInNewContext(code, sandbox);
  return sandbox.window[globalKey] || {};
}

const playerDict = loadDict(path.join(webDir, 'i18n-player.js'), 'GBC_TRANSLATIONS_PLAYER');
const adminDict = loadDict(path.join(webDir, 'i18n-admin.js'), 'GBC_TRANSLATIONS_ADMIN');
const allDict = Object.assign({}, playerDict, adminDict);

function buildTemplateMatchers(dict) {
  const matchers = [];
  for (const key of Object.keys(dict)) {
    if (!key.includes('${') && !/%[ds]/.test(key)) continue;
    const parts = key.split(/(\$\{[^}]+\}|%[ds])/g);
    const regexStr =
      '^' +
      parts
        .map((part) =>
          part.startsWith('${') || /^%[ds]$/.test(part)
            ? '([\\s\\S]*?)'
            : part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'),
        )
        .join('') +
      '$';
    matchers.push(new RegExp(regexStr));
  }
  return matchers;
}

const playerMatchers = buildTemplateMatchers(playerDict);
const allMatchers = buildTemplateMatchers(allDict);

function isCovered(text, dict, matchers) {
  const trimmed = text.replace(/\s+/g, ' ').trim();
  if (!trimmed || !hasCJK.test(trimmed)) return true;
  if (Object.prototype.hasOwnProperty.call(dict, trimmed)) return true;
  const rawTrimmed = text.trim();
  if (Object.prototype.hasOwnProperty.call(dict, rawTrimmed)) return true;
  for (const re of matchers) {
    const m = trimmed.match(re) || rawTrimmed.match(re);
    if (m) {
      // Captured dynamic values must not contain un-translated Chinese phrases
      const captures = m.slice(1);
      if (captures.every((c) => !hasCJK.test(c))) {
        return true;
      }
    }
  }
  return false;
}

function extractHtmlStrings(html) {
  const results = new Set();
  // Strip script, style, comments; replace code/pre with tag boundary so TreeWalker text nodes stay split
  const cleaned = html
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/<script\b[^>]*>[\s\S]*?<\/script>/gi, '')
    .replace(/<style\b[^>]*>[\s\S]*?<\/style>/gi, '')
    .replace(/<code\b[^>]*>[\s\S]*?<\/code>/gi, '<code/>')
    .replace(/<pre\b[^>]*>[\s\S]*?<\/pre>/gi, '<pre/>');

  // Text nodes between tags
  const textRe = />([^<]+)</g;
  let m;
  while ((m = textRe.exec(cleaned)) !== null) {
    const val = m[1].replace(/\s+/g, ' ').trim();
    if (hasCJK.test(val)) results.add(val);
  }

  // Translatable attributes: placeholder, title, aria-label, alt
  const attrRe = /\b(?:placeholder|title|aria-label|alt)\s*=\s*(?:"([^"]*)"|'([^']*)')/gi;
  while ((m = attrRe.exec(cleaned)) !== null) {
    const val = (m[1] !== undefined ? m[1] : m[2]).trim();
    if (hasCJK.test(val)) results.add(val);
  }
  return [...results];
}

function extractJsStrings(code) {
  const results = new Set();
  // Strip comments while preserving strings
  let i = 0;
  const n = code.length;
  while (i < n) {
    const ch = code[i];
    const next = code[i + 1];
    // Line comment
    if (ch === '/' && next === '/') {
      i += 2;
      while (i < n && code[i] !== '\n') i++;
      continue;
    }
    // Block comment
    if (ch === '/' && next === '*') {
      i += 2;
      while (i < n && !(code[i] === '*' && code[i + 1] === '/')) i++;
      i += 2;
      continue;
    }
    // Regex literal heuristic: /.../flags after operator/delimiter
    if (ch === '/' && next !== '/' && next !== '*') {
      let prevIdx = i - 1;
      while (prevIdx >= 0 && /\s/.test(code[prevIdx])) prevIdx--;
      const prevCh = prevIdx >= 0 ? code[prevIdx] : '';
      if (!prevCh || '=(,:!?[{;&|+-*%^~<>'.includes(prevCh)) {
        i++;
        let inClass = false;
        while (i < n && code[i] !== '\n') {
          if (code[i] === '\\') {
            i += 2;
            continue;
          }
          if (code[i] === '[') inClass = true;
          else if (code[i] === ']') inClass = false;
          else if (code[i] === '/' && !inClass) {
            i++;
            while (i < n && /[a-z]/i.test(code[i])) i++;
            break;
          }
          i++;
        }
        continue;
      }
    }
    // Single or double quoted string
    if (ch === "'" || ch === '"') {
      const quote = ch;
      let start = i + 1;
      let str = '';
      i++;
      while (i < n && code[i] !== quote) {
        if (code[i] === '\\' && i + 1 < n) {
          const esc = code[i + 1];
          if (esc === 'n') str += '\n';
          else if (esc === 't') str += '\t';
          else str += esc;
          i += 2;
        } else {
          str += code[i++];
        }
      }
      i++;
      const trimmed = str.trim();
      if (hasCJK.test(trimmed)) {
        if (trimmed.includes('<') && trimmed.includes('>')) {
          for (const inner of extractHtmlStrings(trimmed)) {
            results.add(inner);
          }
        } else {
          results.add(trimmed);
        }
      }
      continue;
    }
    // Template literal (handle nested ${...} including nested backticks/braces)
    if (ch === '`') {
      let str = '';
      i++;
      const readTemplate = () => {
        let buf = '';
        while (i < n) {
          if (code[i] === '\\' && i + 1 < n) {
            const esc = code[i + 1];
            if (esc === 'n') buf += '\n';
            else if (esc === 't') buf += '\t';
            else buf += esc;
            i += 2;
            continue;
          }
          if (code[i] === '$' && code[i + 1] === '{') {
            buf += '${';
            i += 2;
            let braceDepth = 1;
            let exprBuf = '';
            while (i < n && braceDepth > 0) {
              const c = code[i];
              if (c === "'" || c === '"') {
                const q = c;
                let inner = '';
                exprBuf += c;
                i++;
                while (i < n && code[i] !== q) {
                  if (code[i] === '\\' && i + 1 < n) {
                    inner += code[i + 1];
                    exprBuf += code[i] + code[i + 1];
                    i += 2;
                  } else {
                    inner += code[i];
                    exprBuf += code[i++];
                  }
                }
                if (i < n) exprBuf += code[i++];
                if (hasCJK.test(inner.trim())) results.add(inner.trim());
                continue;
              }
              if (c === '`') {
                i++;
                const nested = readTemplate();
                if (hasCJK.test(nested.trim())) results.add(nested.trim());
                exprBuf += '`' + nested + '`';
                continue;
              }
              if (c === '{') braceDepth++;
              else if (c === '}') {
                braceDepth--;
                if (braceDepth === 0) {
                  i++;
                  break;
                }
              }
              exprBuf += code[i++];
            }
            buf += exprBuf + '}';
            continue;
          }
          if (code[i] === '`') {
            i++;
            break;
          }
          buf += code[i++];
        }
        return buf;
      };
      str = readTemplate();
      const trimmed = str.trim();
      if (hasCJK.test(trimmed)) {
        if (trimmed.includes('<') && trimmed.includes('>')) {
          for (const inner of extractHtmlStrings(trimmed)) {
            results.add(inner);
          }
        } else if (!/^\$\{translate\(/.test(trimmed)) {
          results.add(trimmed);
        }
      }
      continue;
    }
    i++;
  }
  return [...results];
}

const targets = [
  { file: 'login.html', type: 'html', scope: 'player' },
  { file: 'ping.html', type: 'html', scope: 'player' },
  { file: 'player.js', type: 'js', scope: 'player' },
  { file: 'status-page.js', type: 'js', scope: 'player' },
  { file: 'theme.js', type: 'js', scope: 'player' },
  { file: 'admin.html', type: 'html', scope: 'admin' },
  { file: 'admin-config.js', type: 'js', scope: 'admin' },
  { file: 'admin-legacy.js', type: 'js', scope: 'admin' },
  { file: 'admin-tokens.js', type: 'js', scope: 'admin' },
];

const ignoredExact = new Set([
  '中文',
  '简体中文',
  '切换到简体中文',
]);

let totalMissing = 0;
for (const target of targets) {
  const fullPath = path.join(webDir, target.file);
  if (!fs.existsSync(fullPath)) continue;
  const content = fs.readFileSync(fullPath, 'utf8');
  const extracted = target.type === 'html' ? extractHtmlStrings(content) : extractJsStrings(content);
  const dict = target.scope === 'player' ? playerDict : allDict;
  const matchers = target.scope === 'player' ? playerMatchers : allMatchers;

  const missing = extracted.filter((s) => {
    if (ignoredExact.has(s)) return false;
    // Pure ${expr} interpolation without static CJK text: inner string literals are checked individually
    if (!hasCJK.test(s.replace(/\$\{[^}]*\}/g, ''))) return false;
    // Ignore console log debug messages ending with ':'
    if (/(失败|回退内置列表):$/.test(s)) return false;
    return !isCovered(s, dict, matchers);
  });

  if (missing.length > 0) {
    totalMissing += missing.length;
    console.log(`\n=== ${target.file} (${target.scope}) — ${missing.length} missing ===`);
    for (const item of missing) {
      console.log('  ' + JSON.stringify(item));
    }
  }
}

console.log(`\nTotal missing i18n strings: ${totalMissing}`);
if (totalMissing > 0) process.exit(1);

// Runtime smoke check for i18n.js engine & template interpolation
const runtimeSandbox = {
  window: {
    confirm: (m) => m,
    alert: (m) => m,
    prompt: (m) => m,
    addEventListener: () => {},
  },
  document: {
    title: '玩家登录 | 嘎嘣脆综合管理系统',
    readyState: 'loading',
    documentElement: { lang: 'zh-CN' },
    addEventListener: () => {},
    dispatchEvent: () => {},
    querySelectorAll: () => [],
  },
  navigator: { language: 'en-US' },
  localStorage: { getItem: () => null, setItem: () => {} },
  CustomEvent: function (name, opts) {
    this.name = name;
    this.detail = opts && opts.detail;
  },
};
runtimeSandbox.window.window = runtimeSandbox.window;
for (const f of ['i18n-player.js', 'i18n-admin.js', 'i18n.js']) {
  vm.runInNewContext(fs.readFileSync(path.join(webDir, f), 'utf8'), runtimeSandbox);
}
const translate = runtimeSandbox.window.GBCI18N.t;
const smokeCases = [
  '玩家登录 | 嘎嘣脆综合管理系统',
  '公告生效时间：2026-12-27 12:00 至 2026-12-28 12:00',
  '公告生效时间：2026-12-27 12:00 起',
  '公告截止时间：2026-12-28 12:00',
  '在线 12:30',
  '离线 12:30',
  '实时状态监控',
  '当前版本：v1.1.9（已是最新）',
  '第三方管理员 API 密钥',
  '节点 survival-1 已启用。',
  '节点 survival-1 已停用。',
  '备份包包含数据库、玩家头像与商城图片；导入恢复兼容完整包、旧版纯数据库 ZIP 与 .db 文件，恢复前将自动备份当前数据并重载服务。',
];
for (const sample of smokeCases) {
  const translated = translate(sample);
  if (hasCJK.test(translated)) {
    console.error(`Runtime translation smoke check failed: ${sample} => ${translated}`);
    process.exit(1);
  }
}
console.log(`Runtime i18n smoke check passed (${smokeCases.length} cases).`);
process.exit(0);
