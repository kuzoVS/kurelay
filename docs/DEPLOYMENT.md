# Развёртывание

## Подготовка RU

```bash
git clone https://github.com/kuzoVS/kuzrelay.git
cd kuzrelay
sudo sh install.sh
sudo kuzrelay api-init RU_PUBLIC_IP
```

Открыть на RU:

```text
8787/tcp          enrollment API, можно закрыть после регистрации
20000-20999/tcp   FRP control range, желательно только от EU IP
25570-25599/tcp   пример диапазона клиентских public listeners
```

Проверка:

```bash
kuzrelay doctor
kuzrelay api-info
kuzrelay api-status
```

## Подготовка EU

На каждом EU:

```bash
git clone https://github.com/kuzoVS/kuzrelay.git
cd kuzrelay
sudo sh install.sh
```

Убедиться, что локальный Xray transport слушает нужный порт:

```bash
ss -lntp | grep -E ':(9443|8443|2083)\b'
```

## Перенос Realm mapping

Исходная строка:

```text
0.0.0.0:25570 -> 65.109.229.112:9443
```

На RU:

```bash
kuzrelay api-token --name eu01-reality --target-port 9443 --public-port 25570
```

Выполнить напечатанную команду на EU `65.109.229.112`. Во FRP mapping EU-адрес заменяется локальным `127.0.0.1:9443`, потому что `frpc` уже работает на нужном EU.

Вторая строка того же EU:

```text
0.0.0.0:25571 -> 65.109.229.112:2083
```

На RU:

```bash
kuzrelay api-token --name eu01-xhttp --target-port 2083 --public-port 25571
```

Выполнить напечатанную команду на том же EU.

## Таблица для нескольких EU

Перед развёртыванием подготовьте уникальные имена и RU-порты:

| Route | RU public port | Выполнить join на | EU local target |
|---|---:|---|---:|
| `eu01-reality` | 25570 | EU-01 | 9443 |
| `eu01-xhttp` | 25571 | EU-01 | 2083 |
| `eu02-reality` | 25572 | EU-02 | 8443 |
| `eu02-xhttp` | 25573 | EU-02 | 2083 |

Один RU-порт нельзя назначить двум маршрутам. KuzRelay отклонит конфликт.

## Проверка маршрута

На RU:

```bash
kuzrelay entry-list
ss -lntp | grep ':25570\b'
journalctl -u kuzrelay-entry-eu01-reality.service -n 50 --no-pager
```

На EU:

```bash
kuzrelay check eu01-reality
kuzrelay logs -n 50 eu01-reality
ss -lntp | grep ':9443\b'
```

Для REALITY можно проверить прохождение handshake с RU на listener, используя корректный SNI вашего inbound.

## Переключение без простоя

1. Не останавливайте Realm.
2. Создайте KuzRelay route на новом временном RU-порту.
3. Проверьте transport и выходной IP.
4. Переведите тестовую группу клиентов.
5. Перенесите основной public-порт после согласованного окна или обновите клиентские конфиги.
6. Остановите старый Realm endpoint только после проверки.

KuzRelay не захватывает уже занятый порт. Для сохранения того же Realm-порта старый listener нужно освободить перед созданием соответствующего public route.

## Удаление

На EU:

```bash
kuzrelay remove eu01-reality
```

На RU:

```bash
kuzrelay entry-remove eu01-reality
```

Удаляйте обе стороны. Удаление только EU оставляет RU route state и systemd unit.
