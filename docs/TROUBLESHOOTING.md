# Диагностика

## Быстрая проверка

RU:

```bash
kuzrelay doctor
kuzrelay api-status
kuzrelay entry-list
systemctl --failed
```

EU:

```bash
kuzrelay doctor
kuzrelay list
kuzrelay check ROUTE_NAME
systemctl --failed
```

## `connect to local service ... connection refused`

FRP работает, но Xray на EU не слушает `target-port`:

```bash
ss -lntp | grep ':9443\b'
kuzrelay logs -n 100 ROUTE_NAME
```

Проверьте порт inbound, состояние RemnaNode и network mode контейнера. Если `frpc` работает на host, а Xray находится в изолированной Docker network, `127.0.0.1` контейнера и хоста — разные адреса.

## Route active, но RU public port не слушает

Public proxy listener появляется после успешной регистрации `frpc`:

```bash
journalctl -u kuzrelay-entry-ROUTE_NAME.service -n 100 --no-pager
ss -lntp | grep ':PUBLIC_PORT\b'
```

Проверьте доступ EU → RU к выделенному control-порту.

## `listener ... is already allocated`

Порт уже записан за другим KuzRelay route:

```bash
kuzrelay entry-list
```

Удалите устаревший route или выберите другой public-порт.

## `public listener port ... is already in use`

Порт занят Realm, nginx, Xray или другим процессом:

```bash
ss -lntp | grep ':PORT\b'
```

KuzRelay намеренно не останавливает и не перезаписывает чужой listener.

## `invalid or expired enrollment token`

Token истёк, уже использован либо закреплён за другим route name. Создайте новый на RU:

```bash
kuzrelay api-token --name ROUTE_NAME --target-port 9443 --public-port PUBLIC_PORT
```

## Certificate fingerprint mismatch

Не отключайте проверку. Получите новую команду непосредственно на доверенном RU через `api-token`. Если сертификат API был пересоздан, старые join-команды больше не подходят.

## Control connection reconnect loop

```bash
kuzrelay logs -f ROUTE_NAME
journalctl -u kuzrelay-entry-ROUTE_NAME.service -f
```

Проверьте:

- EU может подключиться к `RU_IP:CONTROL_PORT`;
- control-порт разрешён firewall/security group;
- время на RU/EU синхронизировано;
- token/config не были заменены только на одной стороне;
- нет потерь, MTU-проблем или rate limiting у провайдера.

## Сбор сведений для issue

Не публикуйте tokens и содержимое secret JSON/TOML. Приложите:

```bash
kuzrelay --version
/opt/frp/frpc --version
uname -a
systemctl status UNIT --no-pager -l
journalctl -u UNIT -n 100 --no-pager
ss -s
```
