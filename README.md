# KuzRelay

[![Tests](https://github.com/kuzoVS/kuzrelay/actions/workflows/tests.yml/badge.svg)](https://github.com/kuzoVS/kuzrelay/actions/workflows/tests.yml)
[![Release](https://img.shields.io/github/v/release/kuzoVS/kuzrelay?display_name=tag)](https://github.com/kuzoVS/kuzrelay/releases)
[![Go](https://img.shields.io/badge/Go-1.23+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License](https://img.shields.io/github/license/kuzoVS/kuzrelay)](LICENSE)

**KuzRelay** — менеджер обратных TCP-туннелей для схемы «один входной RU-сервер → несколько выходных EU-серверов».

Он автоматически разворачивает изолированные пары `frps/frpc`, выдаёт каждому маршруту собственный токен и control-порт, создаёт hardened systemd units и позволяет заменить конфигурации Realm вида:

```text
0.0.0.0:25570 -> EU-01:9443
0.0.0.0:25571 -> EU-01:2083
0.0.0.0:25572 -> EU-02:8443
```

## Зачем

| Возможность | Realm TCP forward | KuzRelay |
|---|---:|---:|
| Публичный RU-порт → локальный порт EU | Да | Да |
| Обратное подключение EU → RU | Нет | Да |
| Автоматическая регистрация EU одной командой | Нет | Да |
| Отдельный токен и процесс на маршрут | Нет | Да |
| Certificate-pinned enrollment API | Нет | Да |
| Автовосстановление через systemd | Зависит от установки | Да |
| Loopback endpoints с одинаковым портом | Вручную | Автоматически |
| Linux amd64 и arm64 | Да | Да |

KuzRelay не требует SSH-ключей, домена, SNI или публичного TLS-сертификата.

## Устойчивость при фильтрации

KuzRelay **может быть стабильнее при сильной или асимметричной фильтрации ТСПУ**, когда соединения, инициированные RU-сервером к зарубежным адресам, деградируют сильнее, чем подключения EU → RU:

- control- и work-соединения инициирует `frpc` на EU в сторону RU;
- зарубежный адрес EU не показывается российскому клиенту — клиент работает только с RU IP;
- `transport.tcpMux = false`: пользовательские соединения не складываются в один общий внешний TCP-поток;
- `transport.poolCount = 128`: соединения для новых клиентов готовятся заранее;
- `transport.maxPoolCount = 10000`: сервер не упирается в стандартный лимит FRP при всплесках подключений;
- потеря пакетов или зависание одного соединения не создаёт общий head-of-line blocking для всех пользователей маршрута;
- каждый маршрут имеет отдельный `frps`, `frpc`, токен и systemd unit;
- FRP transport TLS включён и принудительно требуется без домена и SNI;
- systemd автоматически восстанавливает оборванный control-канал.

Это не универсальный обход блокировок. KuzRelay не изменяет и не маскирует клиентский протокол на публичном RU-порту: устойчивость VLESS/REALITY/XHTTP по-прежнему зависит от настроек Xray. Блокировка RU IP, публичного порта или полный разрыв связности между площадками остановит маршрут.

Подробнее: [архитектура и модель отказов](docs/ARCHITECTURE.md).

## Режимы

### Public — замена Realm

```text
Клиент -> RU_PUBLIC_IP:25570 -> frps -> frpc -> EU 127.0.0.1:9443
```

RU-порт доступен клиентам напрямую. Подходит для переноса существующих Realm mappings.

### Loopback — мост через Xray на RU

```text
Xray RU -> 127.77.0.2:19443 -> frps -> frpc -> EU 127.0.0.1:9443
Xray RU -> 127.77.0.3:19443 -> frps -> frpc -> EU 127.0.0.1:9443
```

Маршруты не публикуются наружу. Xray на RU выбирает нужный EU по inbound tag, routing rule или balancer.

## Быстрый старт

### 1. Установка

На RU и каждом EU:

```bash
git clone https://github.com/kuzoVS/kuzrelay.git
cd kuzrelay
sudo sh install.sh
kuzrelay doctor
```

Установщик:

- собирает один статический Go-бинарник или использует файл из `dist/`;
- устанавливает закреплённый FRP `0.70.1`;
- проверяет официальный SHA-256 архива FRP;
- не изменяет Xray, RemnaNode, `sshd_config` или `authorized_keys`.

### 2. Инициализация RU

Выполняется один раз:

```bash
kuzrelay api-init RU_PUBLIC_IP
```

Значения по умолчанию:

| Назначение | Значение |
|---|---|
| Enrollment API | `0.0.0.0:8787` |
| FRP control range | `20000-20999/tcp` |
| Loopback pool | `127.77.0.0/24` |
| Loopback relay port | `19443` |

С явными параметрами:

```bash
kuzrelay api-init \
  --bind 0.0.0.0:8787 \
  --pool 127.77.0.0/24 \
  --relay-port 19443 \
  --control-range 20000-20999 \
  RU_PUBLIC_IP
```

### 3. Публичный маршрут

Для аналога `0.0.0.0:25570 -> EU-01:9443` выполнить на RU:

```bash
kuzrelay api-token \
  --name eu-01-reality \
  --target-port 9443 \
  --public-port 25570
```

Команда напечатает готовую строку `kuzrelay join ...`. Выполнить её на EU-01.

Для XHTTP того же EU:

```bash
kuzrelay api-token \
  --name eu-01-xhttp \
  --target-port 2083 \
  --public-port 25571
```

Итог:

```text
RU_PUBLIC_IP:25570 -> EU-01 127.0.0.1:9443
RU_PUBLIC_IP:25571 -> EU-01 127.0.0.1:2083
```

EU IP или домен не указывается в маршруте: EU сам подключается обратно к RU. Каждый публичный RU-порт должен быть уникален. API отклоняет занятые и повторно выделенные порты.

### 4. Loopback-маршрут

На RU:

```bash
kuzrelay api-token --name nl --target-port 9443
```

После выполнения напечатанной команды на NL-сервере:

```bash
kuzrelay entry-list
```

Пример:

```text
NAME                 STATE      LISTEN                 CONTROL
nl                   active     127.77.0.2:19443       0.0.0.0:20000
```

Адрес `127.77.0.2:19443` используется как endpoint Xray на RU.

## Десять EU-серверов

Для каждого транспорта создаётся отдельный маршрут:

```bash
kuzrelay api-token --name eu01-reality --target-port 9443 --public-port 25570
kuzrelay api-token --name eu01-xhttp  --target-port 2083 --public-port 25571

kuzrelay api-token --name eu02-reality --target-port 8443 --public-port 25572
kuzrelay api-token --name eu02-xhttp  --target-port 2083 --public-port 25573
```

Каждую напечатанную команду нужно выполнить на соответствующем EU. Массовое развёртывание описано в [deployment guide](docs/DEPLOYMENT.md).

## Балансировка

Один публичный RU-порт может распределять новые TCP-соединения между несколькими уже настроенными loopback-маршрутами:

```bash
kuzrelay balance-add reality-pool 0.0.0.0:25570 \
  127.77.0.2:19443 \
  127.77.0.3:19443 \
  127.77.0.4:19443
```

Обычный `round-robin` выбирает EU по кругу. Ручной weighted round-robin:

```bash
kuzrelay balance-weight reality-pool \
  127.77.0.2:19443=3 \
  127.77.0.3:19443=2 \
  127.77.0.4:19443=1
```

Вес `3:2:1` означает приблизительно такую же долю новых соединений. Вес `0` отключает backend без удаления маршрута. Уже установленные соединения не переносятся между EU.

### Remnawave

KuzRelay получает `address`, `isConnected`, `isDisabled` и `usersOnline` через read-only `GET /api/nodes`. Панельные ноды, которых нет в выбранной relay-группе, игнорируются и автоматически не добавляются.

Автовыбор Remnawave по умолчанию работает в режиме `latency-first`: активные ноды с незаполненной ёмкостью сортируются по ICMP RTT, и новые соединения сначала заполняют лучшую ноду. Остальные активные ноды остаются резервом. Прежний режим распределения по свободной ёмкости включается параметром `--selection capacity`.

```bash
read -rsp 'Remnawave token: ' REMNAWAVE_API_TOKEN; echo
export REMNAWAVE_API_TOKEN
kuzrelay remnawave-init https://panel.example.com

kuzrelay balance-remnawave --capacity-users 1000 reality-pool \
  127.77.0.2:19443=nl.ahuel.net \
  127.77.0.3:19443=sw.ahuel.net \
  127.77.0.4:19443=pl.ahuel.net

kuzrelay remnawave-enable
```

Для Caddy с custom path и `X-Api-Key`:

```bash
read -rsp 'Caddy API key: ' REMNAWAVE_API_KEY; echo
export REMNAWAVE_API_KEY
kuzrelay remnawave-init https://panel.example.com/secret-path/api
```

Подробности, формула весов и dry-run: [интеграция с Remnawave](docs/REMNAWAVE.md).

## Обновления

```bash
kuzrelay update --check
kuzrelay update
kuzrelay update-enable   # еженедельная автоматическая проверка
```

После обновления до версии с новыми transport-параметрами перегенерируйте управляемые FRP-конфиги. Без `--restart` файлы обновляются без воздействия на текущие соединения; с `--restart` параметры применяются немедленно ценой одного запланированного переподключения маршрутов:

```bash
kuzrelay refresh
kuzrelay refresh --restart
```

Бинарник загружается из GitHub Releases и устанавливается только после проверки SHA-256 из `SHA256SUMS`. FRP обновляется повторным запуском `install.sh` с закреплённой версией.

## Firewall

На RU разрешить:

- публичные клиентские порты, например `25570-25589/tcp`;
- `8787/tcp` на время регистрации нод;
- control range `20000-20999/tcp` от адресов EU-серверов.

На EU требуется исходящий доступ к RU control range. Локальные Xray-порты `9443/8443/2083` можно не публиковать наружу, если они доступны `frpc` через loopback или host network.

После регистрации всех EU порт `8787/tcp` можно закрыть в firewall. Действующие маршруты продолжат работать.

## Управление

На EU:

```bash
kuzrelay list
kuzrelay check eu-01-reality
kuzrelay status eu-01-reality
kuzrelay logs -n 100 eu-01-reality
kuzrelay restart eu-01-reality
kuzrelay remove eu-01-reality
```

На RU:

```bash
kuzrelay entry-list
kuzrelay entry-remove eu-01-reality
kuzrelay api-info
kuzrelay api-status
kuzrelay api-logs -n 100
```

Удаление EU route не удаляет RU listener автоматически. После вывода маршрута из эксплуатации удалите обе стороны.

## Безопасность

- enrollment token хранится только в виде SHA-256 и имеет TTL/лимит использований;
- public token привязан к имени маршрута и RU-порту;
- API использует HTTPS и certificate pinning;
- каждый FRP route получает независимый случайный токен;
- секретные JSON/TOML-файлы имеют права `0600`;
- systemd units используют `NoNewPrivileges`, `PrivateTmp`, `ProtectHome`, `ProtectSystem=strict`;
- FRP TLS включён, `tcpMux` отключён.

См. [SECURITY.md](SECURITY.md).

## Масштабирование

Для сервисов устанавливается `LimitNOFILE=1048576`, но фактическая ёмкость зависит от CPU, RAM, conntrack, сетевых лимитов провайдера, RTT и потерь. Перед 10 000 активных соединений измеряйте p95/p99 latency, reconnect time и загрузку одного ядра.

KuzRelay не обещает фиксированную пропускную способность. Для крупных установок используйте несколько RU/EU, отдельные control ranges и нагрузочное тестирование.

## Документация

- [Архитектура](docs/ARCHITECTURE.md)
- [Развёртывание нескольких EU](docs/DEPLOYMENT.md)
- [FRP transport](docs/TRANSPORTS.md)
- [Балансировка и Remnawave](docs/REMNAWAVE.md)
- [Диагностика](docs/TROUBLESHOOTING.md)
- [Политика безопасности](SECURITY.md)
- [Участие в разработке](CONTRIBUTING.md)

## Лицензия

[MIT](LICENSE)
