# FoundPhoenix

<p align="center">
  <strong>Модульный плагин-комбайн, селективный прокси и лаунчер для нативного клиента Discord Phoenix (Rust + GPUI)</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Platform-Windows%2010%2F11-0078D6?style=flat-square" alt="Windows" />
  <img src="https://img.shields.io/badge/Go-1.24%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go" />
  <img src="https://img.shields.io/badge/Plugins-38-ff6b35?style=flat-square" alt="Plugins" />
  <img src="https://img.shields.io/badge/License-MIT-23a55a?style=flat-square" alt="MIT" />
</p>

---

## Зачем нужен FoundPhoenix

Новый нативный клиент **Discord Phoenix** написан на **Rust + GPUI** (Direct3D 11 / DirectComposition) и больше не использует Electron, DOM, CSS или JavaScript — поэтому классические инжекторы вроде Vencord / BetterDiscord / Equicord в нём не работают.

**FoundPhoenix** решает эту проблему без хрупкого патчинга бинарника:
* Поднимает **селективный локальный HTTPS/WSS прокси** с полной поддержкой потокового `zstd-stream` и `zlib-stream` (перехватываются **только** `discord.com` и `*.discord.gg`; войс-медиа, CDN и все остальные сайты идут напрямую без задержек).
* Запускает твой локальный клиент **Discord Phoenix** (`DiscordDevelopment.exe`), перенаправляя трафик через локальный прокси.
* Внедряет **нативные локальные Embed-карточки** прямо в чат Phoenix (красные удалённые сообщения, история правок, переводчик, превью ZIP, поиск по картинке, инфо о сервере).
* Даёт **всплывающую Command Palette (`Alt+P`)** без постоянных оверлеев поверх окна, **веб-дашборд** в стиле Vencord/Equicord, **Discord RPC** и системные Win32-хуки (`NoF1`, глобальные хоткеи, Windows-уведомления).

---

## Требования

> **Важно:** FoundPhoenix **не содержит** внутри себя файлов Discord. Для запуска тебе уже нужна установленная или локальная сборка **Discord Phoenix** (`DiscordDevelopment.exe`) — официальный early-access билд или любая локальная сборка Phoenix для Windows.

* **ОС:** Windows 10 / 11 (x64)
* **Клиент:** установленный `DiscordDevelopment.exe` (Discord Phoenix)
* **Для сборки из исходников (опционально):** Go 1.24+

---

## Быстрый старт

### Вариант 1: Готовый релиз
1. Скачай `FoundPhoenix.exe` из раздела **[Releases](../../releases)** (при желании можно положить прямо в папку с распакованным `DiscordDevelopment.exe` — тогда путь подхватится автоматически).
2. Запусти `FoundPhoenix.exe` (или `run.bat`).
3. В браузере автоматически откроется панель управления **FoundPhoenix Control Center** (`http://127.0.0.1:48922`).
4. Во вкладке **Voice, RPC & Настройки** укажи путь к твоему `DiscordDevelopment.exe` из той папки, куда ты распаковал Discord Phoenix (или передай через флаг `--phoenix-path="C:\путь\к\DiscordDevelopment.exe"`).
5. Нажми **«Установить CA»** в верхнем баннере и подтверди стандартное окно Windows — это добавит локальный сертификат `FoundPhoenix Local Root CA` только в хранилище текущего пользователя (`CurrentUser\Root`).
6. Нажми **«Перезапустить Phoenix»** — FoundPhoenix запустит твой `DiscordDevelopment.exe` через локальный прокси (`127.0.0.1:48921`).

### Вариант 2: Сборка из исходников
```powershell
git clone https://github.com/gamma228/FoundPhoenix.git
cd FoundPhoenix
go test ./...
go build -ldflags="-s -w" -o FoundPhoenix.exe .
.\FoundPhoenix.exe
```

### Аргументы командной строки
```text
FoundPhoenix.exe --no-launch       # Запустить прокси и дашборд без автозапуска Phoenix
FoundPhoenix.exe --no-browser      # Не открывать браузер при старте
FoundPhoenix.exe --phoenix-path=.. # Указать путь к DiscordDevelopment.exe
FoundPhoenix.exe --install-ca      # Установить локальный Root CA и выйти
FoundPhoenix.exe --uninstall-ca    # Полностью удалить локальный Root CA из Windows
FoundPhoenix.exe --restore-pac     # Восстановить исходный системный PAC Windows и выйти
```

---

## Горячие клавиши

| Комбинация | Действие |
|---|---|
| `Alt + P` или `Ctrl + Shift + K` | Открыть всплывающую **Command Palette** (закрывается по `Esc` или клику мимо) |
| `Ctrl + Shift + D` | Переключить **FakeDeafen** |
| `Ctrl + Shift + A` | Переключить **GameActivityToggle** (скрыть игровую/Spotify активность) |
| `Ctrl + Shift + S` | Переключить **SilentMessageToggle** (тихие сообщения без пуша) |
| `Ctrl + Shift + R` | **ReadAllNotifications** (отметить все каналы прочитанными) |
| `Ctrl + Shift + P` | Открыть полный веб-дашборд `http://127.0.0.1:48922` |

---

## Список плагинов (38)

### Приватность и сеть
* **AntiTelemetry** — блокирует `/science`, метрики, аналитику и отправку краш-репортов.
* **SilentTyping** — скрывает индикатор «печатает...» от всех собеседников.
* **SilentMessageToggle** — отправляет сообщения с флагом `SUPPRESS_NOTIFICATIONS` (также работает разовый префикс `!s текст`).
* **ClearURLs** — автоматически вырезает трекинг-параметры (`utm_*`, `si`, `fbclid`, `gclid`, `yclid`, `igsh` и др.) из отправляемых ссылок.
* **GameActivityToggle** — мгновенно скрывает текущую активность из `PRESENCE_UPDATE`.
* **FixImagesQuality** — переписывает сжатые ссылки `media.discordapp.net` на оригинал `cdn.discordapp.com` (сохраняя подписанные токены доступа).
* **SearchFix** — автоматически повторяет поисковые запросы при временных ошибках 202/5xx.

### Сообщения и логи (прямо в чате Phoenix)
* **MessageLoggerEnhanced** — кэширует полный JSON сообщений; при удалении оставляет сообщение в чате с зачёркиванием и **ярко-красным Embed** (или фиолетовым при **Ghost Ping**), сохраняет удалённые/отредактированные сообщения на диск (переживают перезагрузку ПК), дописывает inline-историю правок `✏️ ~~старый текст~~` и даёт фильтры по автору/серверу/каналу/времени и очистку (`!del`, `!cleardel`) в дашборде.
* **SedEnhanced** — отправь `s/старое/новое/g` чтобы отредактировать своё последнее сообщение в канале.
* **SendTimestamps** — автоматически заменяет `@in(15m)`, `@in(2h)`, `@at(21:30)`, `@time(18:00)`, `@now` на нативные таймстемпы Discord `<t:...:R>`.
* **Translate+** — `!tr en текст` переводит исходящее сообщение перед отправкой; реплай `!tr [язык]` показывает перевод чужого сообщения локальным Embed прямо в чате.
* **AutoTranslate (В чате)** — автоматически подставляет перевод иностранных входящих сообщений прямо под текстом сообщения в чате Phoenix.
* **MessageLinkEmbeds** — подставляет нативный Embed-превью с текстом и автором под ссылками на сообщения Discord прямо в чате.
* **ZipPreviewAuto** — автоматически прикрепляет дерево файлов внутри `.zip`-вложений прямо под сообщением в чате.
* **BetterInvites** — показывает срок действия инвайта, пригласившего и счётчик участников/онлайна прямо под ссылками-приглашениями в чате.
* **MessageLatency** — добавляет метку `⏱` задержки доставки, если сообщение шло дольше 2.5 сек.
* **Streaks** — считает серии ежедневного общения в ЛС (DM streaks).
* **ViewRaw** — просмотр сырого JSON сообщений в чате (`!raw`) и дашборде.

### Социалка, радар и серверы
* **ProfileEnhancer (Bio Card)** — встраивает прямо в карточку профиля в Phoenix блок `VoiceStats`, `Streaks`, текущий войс, `ShowTimeoutDuration`, дату знакомства и `GitHubRepos`.
* **PlatformIndicators** — отображает значки устройства (`🖥️` / `📱` / `🌐` / `🎮`) прямо рядом с никами пользователей в чате, ЛС, профилях и списке участников Phoenix.
* **ShowRolesInChat** — показывает тег высшей роли `[Role]` рядом с никами участников на серверах.
* **RelationshipNotifier** — Windows-уведомление и журнал, если тебя удалили из друзей, группы или сервера.
* **IRememberYou** — локальный справочник всех пользователей и серверов, с которыми ты пересекался.
* **BypassStatus** — Windows-уведомления от выбранных юзеров/каналов даже в режиме «Не беспокоить».
* **ReadAllNotifications** — отметка всех непрочитанных каналов прочитанными в один клик/хоткей.
* **ShowHiddenChannels** — просмотр скрытых/ограниченных каналов сервера в дашборде и командой `!hidden`.
* **ServerInfo** — полная статистика сервера в дашборде и командой `!serverinfo`.

### Голосовые каналы и стримы
* **FakeDeafen** — отправляет серверу `self_deaf: true`, пока сам клиент продолжает воспроизводить звук.
* **WhosWatching** — живой список и Windows-уведомления о зрителях твоего стрима (`STREAM_UPDATE`).
* **UserVoiceShow** — показывает в реальном времени, кто сейчас в каком голосовом канале.
* **FollowVoiceUser** — автоматическое следование за выбранным другом по войсам (`!follow @user`).
* **WaitForSlot** — ждёт освобождения места в переполненном войс-канале и мгновенно заходит (`!wait #канал`).
* **VoiceRejoin** — после перезапуска Phoenix предлагает вернуться в последний голосовой канал (в дашборде, `Alt+P` или `!rejoin`) вместо принудительного автозахода.
* **VoiceStats & CallTimer** — таймер текущего звонка и лидерборд времени в войсе с друзьями.
* **RandomVoice** — подключение в случайный голосовой канал (`!randomvc`).

### Чат-команды, RPC и система
* **ChatCommands Pack** — локальные Embed-ответы прямо в чате без красных ошибок отправки:
  * `!help` — список всех команд прямо в чате
  * `!g <запрос>` — **GoogleThat**
  * Реплай `!quote` — **Quoter** (генерация стильной PNG-цитаты с аватаркой и загрузка в чат)
  * Реплай `!petpet` / `!petpet @user` — **PetPet** (генерация анимированного GIF и загрузка в чат)
  * Реплай `!dl` — **DownloadAllAttachments** + **VoiceDownload** (сохраняет файлы и `.ogg` войсы в `data/downloads/`)
  * Реплай `!export` — **ExportMessages** (экспорт в Markdown в `data/exports/`)
  * Реплай `!zip` — **ZipPreview** (дерево файлов внутри `.zip` прямо в чате)
  * Реплай `!ris` — **ReverseImageSearch** (Google Lens, Yandex Images, SauceNAO)
  * Реплай `!icon` — **ViewIcons** (аватар 1024px прямо в чате)
  * Реплай `!raw` — **ViewRaw** (JSON сообщения прямо в чате)
* **CustomRPC & MusicRichPresence** — локальный Discord IPC (`\\.\pipe\discord-ipc-0`) для кастомного Rich Presence и скробблинга **Last.fm / ListenBrainz**.
* **Command Palette (`Alt+P`)** — всплывающее меню быстрых тумблеров.
* **NoF1** — Win32 keyboard hook, блокирующий случайное открытие справки по `F1` в окне Phoenix.

---

## Безопасность и приватность

* **Локальный CA генерируется уникально на твоём ПК** в папке `data/` — приватный ключ никогда никуда не передаётся.
* **Селективный перехват:** TLS-инспекция применяется **только** к `discord.com` и `*.discord.gg`. Все остальные домены (включая банки, браузер, медиа-серверы и игры) идут напрямую сквозным TCP-туннелем без MITM.
* **Токен авторизации** хранится **исключительно в оперативной памяти** во время работы прокси и никогда не записывается в файлы или логи.
* **Удаление в 1 клик:** нажми *«Удалить Root CA из Windows»* в дашборде или выполни `FoundPhoenix.exe --uninstall-ca`.

---

## Архитектура проекта

```text
FoundPhoenix/
├── main.go                       # Точка входа, хоткеи, Command Palette, лаунчер
├── internal/
│   ├── certs/ca.go               # Генерация Root CA, динамических leaf-сертификатов и управление Windows Cert Store
│   ├── config/config.go          # Конфигурация, авто-поиск Phoenix, каталог из 38 плагинов
│   ├── proxy/
│   │   ├── proxy.go              # Селективный HTTPS CONNECT / TCP passthrough прокси
│   │   ├── rest.go               # REST-хуки, gzip, SearchFix
│   │   └── gateway.go            # Двунаправленный WebSocket Gateway прокси (zstd-stream / zlib-stream / JSON)
│   ├── plugins/engine.go         # Реализация плагинов, MessageLogger, локальные Embed-ответы
│   ├── commands/commands.go      # Генераторы Quoter PNG / PetPet GIF, Translate, ZipPreview, загрузки
│   ├── rpc/rpc.go                # Discord Local IPC + Last.fm / ListenBrainz
│   ├── store/store.go            # Потокобезопасное хранилище, кэш сообщений, SSE-брокер
│   ├── web/                      # Встроенный веб-дашборд (go:embed)
│   └── winapi/                   # Нативные Win32-вызовы (NoF1 hook, Global Hotkeys, Toast, Alt+P Command Palette)
```

---

## Дисклеймер

Проект создан в образовательных целях и для личного удобства. Использование сторонних модификаций клиента может нарушать Terms of Service Discord — используй на свой страх и риск. FoundPhoenix не содержит функций обхода платных подписок (Nitro) или серверных ограничений прав доступа.
