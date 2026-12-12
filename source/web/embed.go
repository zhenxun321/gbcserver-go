package web

import "embed"

// EmbeddedFiles 包含程序内嵌的只读前端静态资源（单一真源，避免构建期维护双副本）。
//
//go:embed admin.html login.html ping.html admin.css admin-config.js admin-legacy.js admin-tokens.js player.js status-page.js theme.js interaction-effects.js i18n.js i18n-player.js i18n-admin.js minecraft-items.json system-redesign.css material.css shell-layout.css interaction-effects.css theme.css visual-polish.css status-redesign.css vendor/fontawesome/css/fontawesome.min.css vendor/fontawesome/css/solid.min.css vendor/fontawesome/webfonts/fa-solid-900.woff2 vendor/fontawesome/webfonts/fa-solid-900.ttf vendor/fontawesome/LICENSE.txt images/logo.png images/default_item.png
var EmbeddedFiles embed.FS
