# Архитектура KuzRelay

## Компоненты

```mermaid
flowchart LR
    Client["VPN client"] -->|"VLESS / REALITY / XHTTP"| RU["RU public listener"]
    RU --> FRPS["Dedicated frps"]
    FRPC["Dedicated frpc"] -->|"TLS, tcpMux=false"| FRPS
    FRPC --> EU["EU Xray on localhost"]
    API["Pinned HTTPS enrollment API"] -.->|"provisions token, port and units"| FRPS
```

KuzRelay управляет control plane. Пользовательский трафик передаёт FRP; Go API не находится в data path.

## Один маршрут

Для каждого route создаются:

- RU state: `/etc/kuzrelay/entries/NAME.json`;
- RU FRP config: `/etc/kuzrelay/frps/NAME.toml`;
- RU unit: `kuzrelay-entry-NAME.service`;
- EU state: `/etc/kuzrelay/relays/NAME.json`;
- EU FRP config: `/etc/kuzrelay/frpc/NAME.toml`;
- EU unit: `kuzrelay-NAME.service`;
- отдельный 384-битный случайный FRP token;
- отдельный FRP control port.

Такой дизайн намеренно использует больше процессов, чем один общий `frps/frpc`, но ограничивает blast radius: перезапуск, ошибка конфигурации или утечка токена одного маршрута не затрагивают остальные.

## Регистрация EU

```mermaid
sequenceDiagram
    participant Admin
    participant RU as RU KuzRelay API
    participant EU as EU KuzRelay
    participant Systemd

    Admin->>RU: api-token --name eu01 --public-port 25570
    RU-->>Admin: pinned one-time join command
    Admin->>EU: run join command
    EU->>RU: HTTPS enroll + token
    RU->>RU: allocate control port and FRP secret
    RU->>Systemd: create/start dedicated frps
    RU-->>EU: endpoint + control port + FRP secret
    EU->>Systemd: create/start dedicated frpc
    EU->>RU: FRP TLS control connection
```

API certificate is self-signed. EU does not trust it globally; it compares the exact SHA-256 fingerprint embedded in the join command.

## Public mode

`--public-port 25570` creates:

```text
frps proxyBindAddr = 0.0.0.0
frpc remotePort     = 25570
frpc localIP        = 127.0.0.1
frpc localPort      = target-port
```

The public port is stored in token claims. A token issued for `eu01:25570` cannot enroll another route name, and allocation rejects duplicate or locally occupied ports.

## Loopback mode

Without `--public-port`, RU allocates an address from `127.77.0.0/24`. Multiple routes can use the same relay port because each receives a distinct loopback IP.

## Поведение при ТСПУ

FRP work connections are initiated by EU toward RU. This can help when filtering or routing degradation is asymmetric and new RU → EU connections fail more often. Disabling FRP TCP multiplexing prevents all user flows from sharing one outer TCP congestion window and one head-of-line failure domain.

This is a topology advantage, not traffic disguise. On a public listener DPI still observes the original client protocol. REALITY/XHTTP resistance remains the responsibility of Xray configuration.

## Модель отказов

| Отказ | Результат |
|---|---|
| Enrollment API недоступен | Новые EU не регистрируются; существующие routes работают |
| Один `frpc` завершился | Systemd перезапускает один route |
| Один control port заблокирован | Недоступен только соответствующий route |
| RU public IP заблокирован | Public routes на этом RU недоступны |
| EU Xray port не слушает | FRP активен, user connections получают local connect error |
| Межсерверный TCP полностью разорван | Route не работает до восстановления связности |

## Масштабирование

`tcpMux=false` увеличивает число TCP-соединений и handshakes. Это осознанный обмен ресурсов на изоляцию потоков. Для высокой нагрузки контролируйте:

- `ss -s` и количество established sockets;
- conntrack usage;
- soft/hard nofile limits;
- CPU одного `frps/frpc` процесса;
- retransmits, RTT и packet loss;
- p95/p99 connection establishment time;
- reconnect impact.
