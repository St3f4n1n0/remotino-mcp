# remotino-mcp

**Fai diagnosticare e riparare a Claude (o a qualsiasi client MCP) un PC Windows sul tuo banco, senza installarci nulla.**

[🇬🇧 Read in English](README.md)

remotino-mcp è composto da due piccoli programmi Go senza dipendenze:

- **`remotino-agent.exe`** gira sul PC in assistenza. È un server
  [MCP](https://modelcontextprotocol.io) temporaneo via HTTP sulla LAN,
  protetto da un token monouso. Non installa servizi, non scrive nel registro e
  non lascia file, a parte un log di audit. Si chiude quando chiudi la sua
  finestra.
- **`remotino-bridge.exe`** gira sulla workstation del tecnico come server MCP locale
  (stdio) dentro Claude Desktop, OpenCode o qualsiasi client MCP. Trova gli
  agent in LAN e inoltra loro le chiamate dell'AI. Si configura una volta sola;
  poi ci si collega a ogni nuovo PC **senza toccare la configurazione né
  riavviare il client**.

```
Claude / OpenCode ⇄ remotino-bridge.exe (workstation) ──LAN: HTTP + token──▶ remotino-agent.exe (PC in assistenza)
                                 └──UDP 38712: ricerca autenticata──▶
```

## Cosa può fare l'AI sul PC

| Area | Tool |
|---|---|
| Diagnosi | `system_info`, `health_report` (dischi, SMART/reliability counter, volumi, errori disco recenti nel registro eventi) |
| Shell e file | `shell_exec` (PowerShell con timeout), `read_file`, `list_dir`, `write_file` |
| Interfaccia | `snapshot` (albero UI Automation con elementi numerati e screenshot annotato opzionale), `element` (click/scrittura per ID), `wait_for` (attende che una finestra o un testo compaia o sparisca) |
| Schermo e input | `screenshot` (DPI-aware, multi-monitor), `mouse`, `keyboard` (testo Unicode e scorciatoie) |
| Finestre e app | `window` (elenco, primo piano, riduci, ingrandisci, chiudi, sposta, avvio di `.msc` e `ms-settings:`…), `clipboard`, `notify` (notifica per chi è al PC) |
| Privilegi | `request_elevation`: chiede all'utente i privilegi di amministratore via UAC e riavvia l'agent elevato **con lo stesso token e la stessa porta**; la sessione riprende da sola |

Nel bridge gli stessi tool si chiamano `pc_*`. Ci sono anche `lab_discover`,
`lab_connect`, `lab_status`, `lab_use` e `lab_disconnect`, per lavorare su più
PC insieme.

## Avvio rapido

### 1. Workstation (una volta sola)

Scarica `remotino-bridge_<versione>_windows.zip` dalle
[Release](../../releases), estrailo e lancia **`installa-remotino-bridge.cmd`** da
utente normale (non con "Esegui come amministratore"). Lo script copia
`remotino-bridge.exe` in `%LOCALAPPDATA%\remotino-bridge` e lo registra nella
configurazione di Claude Desktop. Poi chiudi del tutto Claude Desktop, anche
dall'area di notifica, e riaprilo.

Gli esempi di configurazione manuale per Claude Desktop e OpenCode sono nel
[README in inglese](README.md#1-workstation-once).

### 2. Ogni PC in assistenza

1. Copia il contenuto di `remotino-agent_<versione>_windows.zip` su una
   chiavetta USB o su una condivisione UNC.
2. Fai doppio clic su **`avvia-remotino-agent.cmd`**. L'agent chiede i privilegi di
   amministratore. Se l'utente rifiuta, parte comunque con tutto ciò che non ne
   ha bisogno, e l'AI potrà richiederli più tardi con `request_elevation`.
3. La console mostra la riga da incollare in chat, per esempio
   `collegati a 192.168.1.50:38711 token 3f9c…`.
4. A fine lavoro chiudi la finestra della console. Le regole firewall
   temporanee vengono rimosse.

## Opzioni dell'agent

| Opzione | Significato |
|---|---|
| `-mode` | `lan` (default): solo LAN, nessun download. `remoto` (o `remote`): a ogni avvio scarica l'ultima versione di cloudflared in una cartella privata sotto %TEMP%, la verifica con lo SHA-256 delle note di rilascio di Cloudflare ed espone un URL pubblico temporaneo (tunnel Cloudflare, senza account né dominio); rimosso all'uscita. L'URL resta lo stesso dopo `request_elevation`. Senza `-mode` l'agent lo chiede all'avvio. |
| `-token` / `REMOTINO_TOKEN` | Token di laboratorio fisso (almeno 16 caratteri) al posto di quello monouso. Con `labtoken.txt` accanto al launcher basta dire "collegati al PC". |
| `-elevate` | All'avvio chiede i privilegi di amministratore; se rifiutati parte con funzioni ridotte. |
| `-fw` | Se elevato, crea regole firewall temporanee (solo reti private e di dominio) e le rimuove all'uscita. |
| `-awake` | Tiene il PC sveglio, lo schermo acceso e disattiva il blocco per inattività finché l'agent è aperto. Non modifica nulla in modo permanente. |
| `-control shared` | Se l'utente tocca mouse o tastiera, l'AI si ferma per 10 secondi; può forzare (`force=true`) solo con il consenso dell'operatore. Con `full` non si ferma mai. |
| `-allow` | Solo questi IP o reti possono collegarsi e vedere il PC nella ricerca. |
| `-deny` | Disattiva singoli tool, per esempio `shell_exec,write_file` per un'assistenza solo grafica. |
| `-screen=false` | Disattiva i tool di schermo, input, finestre e interfaccia. |

## Sicurezza

Leggi [SECURITY.md](SECURITY.md). In sintesi:

- Chi ha il token controlla il PC con i privilegi dell'agent. Il token è
  casuale a 128 bit e, di default, vale per una sola sessione.
- Il traffico è **HTTP in chiaro sulla LAN**: va usato su reti fidate. Per PC
  fuori dalla LAN usa `-mode remoto` o una rete privata sovrapposta
  (Tailscale, WireGuard), mai un port forwarding.
- Con `-mode remoto` il traffico è HTTPS fino a Cloudflare e poi passa nel
  tunnel cifrato fino al PC. Cloudflare termina il TLS, quindi potrebbe vedere
  il traffico. L'agent ascolta solo su 127.0.0.1, usa sempre un token monouso
  (`labtoken.txt` viene ignorato) e applica blocco dei tentativi e `-allow`
  all'IP reale di chi si collega. cloudflared viene verificato con lo SHA-256
  pubblicato nelle note di rilascio e ricontrollato subito prima dell'avvio.
- Le richieste dai browser vengono rifiutate, il che blocca DNS rebinding e
  CSRF. Dopo 10 token sbagliati l'IP viene bloccato per un minuto, e i
  tentativi compaiono in console.
- La ricerca in LAN non invia mai il token. L'agent dimostra di conoscerlo con
  un HMAC su un nonce, legato a host, porta e IP, e il bridge invia il token
  solo a chi supera la verifica.
- Ogni comando, scrittura e azione di input finisce in
  `%TEMP%\remotino-agent-audit.log` sul PC. Del testo digitato si registra solo la
  lunghezza, e `snapshot` non legge mai i campi password.

## Falsi positivi degli antivirus

Un eseguibile non firmato che cattura lo schermo, simula l'input ed esegue
comandi da remoto assomiglia a un RAT per le euristiche. Dalla 2.0.3 l'agent
evita gli schemi che i motori comportamentali (per esempio Kaspersky
`PDM:Trojan.Win32.Generic`) associano ai malware: PowerShell parte con una riga
di comando leggibile e riceve lo script dallo standard input (niente
`-EncodedCommand` né `-ExecutionPolicy Bypass`), e gli exe hanno informazioni di
versione e manifest. La modalità remota continua a scaricare ed eseguire
cloudflared a ogni avvio: se un antivirus segnala quel passaggio, su quel PC usa
la modalità LAN o consenti la cartella dell'agent. Se un
antivirus lo blocca ancora, ripristinalo e segnala il falso positivo al
produttore, oppure firma gli exe con un certificato di firma del codice.

## Build

Serve Go ≥ 1.27. Lancia `./build.sh 1.0.0` (Linux/macOS/WSL) oppure
`.\build.ps1 -Version 1.0.0` (Windows). I pacchetti finiscono in `dist/`. Un
tag `v*` su GitHub compila e pubblica la release in automatico.

## Licenza

[MIT](LICENSE) © 2026 St3f4n1n0
