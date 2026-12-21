<p align="center">
  <img src="assets/logo.png" alt="TessyClone Logo" width="600">
</p>

# TessyClone v2 — Linux UEFI Edition

**TessyClone** è un sistema live avviabile da chiavetta USB per **clonare un disco Windows master su uno o più dischi contemporaneamente (1-a-N)**. Parte in pochi secondi, mostra un'interfaccia grafica touch/mouse/tastiera e fa tutto da solo: tabella delle partizioni, copia intelligente, espansione della partizione Windows e pulizia post-clonazione.

La v2 è una riscrittura completa: la vecchia versione basata su **WinPE / C#** è stata sostituita da un mini sistema **Linux (Alpine)** con motore in **Go** e interfaccia nativa **C++ (SDL2 + Dear ImGui)**. La ISO passa da ~1,8 GB a **~41 MB**.

> La versione WinPE originale (v1.0) è conservata nel branch [`winpe-legacy`](https://github.com/xT3SSY/TessyClone/tree/winpe-legacy) e nella release [v1.0](https://github.com/xT3SSY/TessyClone/releases/tag/v1.0).

## Download

[![Scarica TessyClone_Linux_x64.iso](https://img.shields.io/badge/Download_ISO-TessyClone__Linux__x64.iso-2EA043?style=for-the-badge&logo=linux&logoColor=white)](https://github.com/xT3SSY/TessyClone/releases/latest/download/TessyClone_Linux_x64.iso)

- **Download diretto:** [`TessyClone_Linux_x64.iso`](https://github.com/xT3SSY/TessyClone/releases/latest/download/TessyClone_Linux_x64.iso)
- **Tutte le versioni e changelog:** [Releases](https://github.com/xT3SSY/TessyClone/releases)

### Avvio rapido

1. **Scarica** la ISO.
2. **Scrivila** su una chiavetta USB con **Rufus** (schema partizione **GPT**, destinazione **UEFI**) oppure copiala su **Ventoy**.
3. **Avvia** il PC dalla chiavetta (menu di boot UEFI). Se l'avvio viene bloccato, **disattiva il Secure Boot** dal BIOS/UEFI.
4. Scegli il **disco sorgente**, spunta le **destinazioni**, scegli la modalità e premi **Clona su Selezionati**. Rispondi **Sì/No** alla domanda sullo spegnimento e conferma.

**Requisiti:** PC x86_64 con firmware **UEFI** (l'avvio Legacy/BIOS non è supportato).

## Funzioni principali

### Clonazione intelligente 1-a-N
- **Il disco sorgente viene letto una sola volta**, anche con molte destinazioni: i dati passano da un buffer in RAM da 64 MB e vengono scritti in parallelo su tutti i dischi (multicast).
- **Copia solo i dati usati**: le partizioni **NTFS** ed **ext2/3/4** vengono copiate con `partclone`, saltando lo spazio libero. Le altre partizioni (EFI, MSR, BitLocker, sconosciute) vengono copiate blocco per blocco.
- **Una destinazione sola → copia diretta** disco-a-disco (`partclone -b`), senza passaggi intermedi.

### Tre modalità di clonazione
| Modalità | Quando usarla |
|---|---|
| **1 alla volta (Sicura)** | Alimentazione limitata o adattatori economici: un disco dopo l'altro, in copia diretta. |
| **Max 2 alla volta** | Compromesso tra velocità e carico su alimentatore/chipset. |
| **Tutti insieme (Multicast)** | Massima velocità: tutte le destinazioni in parallelo da un'unica lettura. |

Con le modalità a gruppi, i dischi vengono ordinati in automatico: prima gli NVMe nativi (x4/x2), poi gli NVMe su slot x1, poi SATA e infine USB.

### Dischi più grandi, uguali o più piccoli
- **Destinazione uguale o più grande**: la tabella GPT viene copiata identica, con **Disk GUID e GUID delle partizioni preservati** (il BCD di Windows resta valido). Se il disco è più grande di almeno 256 MB, la partizione di **ripristino (WinRE) viene spostata in fondo** e la **partizione Windows viene espansa** con `ntfsresize` per usare tutto lo spazio.
- **Destinazione più piccola**: viene creato uno schema GPT UEFI standard (EFI + MSR + Windows + WinRE) dimensionato sul nuovo disco, sempre con i GUID originali. La partizione Windows viene copiata **a livello di file** con `wimcapture | wimapply` in streaming, senza file intermedi. Basta che lo spazio occupato sulla sorgente, più 1 GB, entri nel disco di destinazione.
- **Sorgenti MBR** supportate per destinazioni uguali o più grandi.

### Preparazione e finalizzazione automatiche
- **TRIM preventivo** (`blkdiscard`) delle destinazioni SSD/NVMe prima della scrittura (saltato se il disco è già vuoto), poi `wipefs` e azzeramento delle vecchie tabelle.
- **Pulizia di `hiberfil.sys` e `swapfile.sys`** con `ntfs-3g`, così il PC clonato si avvia a freddo anche se la sorgente aveva l'Avvio rapido attivo.
- Preparazione e finalizzazione girano **in parallelo** su tutti i dischi.

### Affidabilità
- **Isolamento dei dischi guasti**: se una destinazione dà errore di I/O, viene esclusa e le altre proseguono fino alla fine.
- **Watchdog anti-blocco**: un disco che non scrive per più di 30 secondi (tipico di alcuni NVMe che si bloccano) viene espulso automaticamente per non fermare gli altri.
- **Rilevamento della disconnessione della sorgente**, con interruzione immediata.
- **Controlli di sicurezza**: la sorgente non può mai essere scelta come destinazione; capienza e dimensione dei settori vengono verificate prima di iniziare.

### Interfaccia e strumenti
- Interfaccia grafica nativa a schermo intero (framebuffer/DRM, senza Xorg), con mouse, tastiera, touchpad e touchscreen. Il cursore è gestito da un thread dedicato e si muove in tempo reale, con accelerazione del puntatore. All'avvio viene impostata la risoluzione nativa dello schermo (`video=efifb:auto`) e l'interfaccia si ridimensiona in automatico, da 800x600 fino al 4K.
- Avanzamento in tempo reale: percentuale, velocità media mobile, tempo trascorso, tempo stimato e stato di ogni disco.
- **Pulisci Dischi**: cancella completamente le destinazioni selezionate (TRIM + wipefs + azzeramento GPT/MBR).
- **Spegnimento al termine**: dopo **Clona su Selezionati** un prompt chiede *"Vuoi spegnere il PC al termine?"* (Sì/No). Con Sì, a fine clonazione parte un conto alla rovescia di 5 secondi, annullabile.
- **Report di sessione**: al termine viene salvato `TessyClone_Report.txt` con data, dischi, esiti, velocità e diagnostica (`lsblk`, `dmesg`) nella cartella `TessyClone_Reports` della chiavetta (o in `/tmp` se la chiavetta è in sola lettura). Il report viene sostituito a ogni clonazione: ne resta sempre uno solo, il più recente.
- Scorciatoie: **F5** aggiorna l'elenco dischi, **F12** apre una shell di emergenza.
- Supporto a controller **Intel VMD/RST**, NVMe, SATA/AHCI, USB (UAS) e Thunderbolt, hub e periferiche USB-C.

## Come funziona

```text
┌───────────────────────────┐   JSON su stdin/stdout   ┌─────────────────────────────┐
│ GUI  (C++, SDL2, ImGui)    │ ───────────────────────▶ │ Motore (Go)                  │
│ /usr/bin/tessyclone        │ ◀─────────────────────── │ /usr/bin/tessyclone-engine   │
└───────────────────────────┘   progresso, stati, log  └──────────────┬──────────────┘
                                                                       │ avvia e coordina
                                          partclone · wimlib · sgdisk · ntfs-3g · ntfsresize
```

- **GUI** (`gui/src`): disegna l'interfaccia direttamente su framebuffer/DRM e legge l'input da `evdev`.
- **Motore** (`internal/engine`, `internal/disks`): rileva i dischi da `/sys` e `blkid`, pianifica la clonazione e coordina gli strumenti di sistema.
- **Sistema live**: kernel `linux-lts` di Alpine con initramfs compresso `zstd`, avviato da GRUB2 UEFI. Il tutto gira in RAM: la chiavetta può essere rimossa dopo l'avvio.

## Struttura del repository

```text
TessyClone/
├── assets/                      # Logo
├── boot/grub/grub.cfg           # Menu di avvio GRUB (normale / debug)
├── build/
│   ├── build-win-native.py      # Build della ISO su Windows senza WSL/Docker
│   └── build-iso.sh             # Build della ISO su Linux/WSL2/Docker (Alpine)
├── cmd/tessyclone-engine/       # Entrypoint del motore (protocollo IPC JSON)
├── internal/
│   ├── disks/                   # Rilevamento dischi, partizioni, spazio usato
│   └── engine/                  # Clonazione, pulizia, report, spegnimento
├── gui/
│   ├── src/                     # Interfaccia C++ (framebuffer, evdev, client motore)
│   └── third_party/             # Dear ImGui, nlohmann/json (MIT)
├── rootfs/init                  # Script di avvio del sistema live
├── Build-Linux-ISO.ps1          # Wrapper di build per Windows (WSL2 → Docker → nativo)
├── Dockerfile                   # Ambiente di build Alpine
└── go.mod
```

## Compilare la ISO

Il risultato è `TessyClone_Linux_x64.iso` nella cartella del progetto.

### Su Windows 11 (consigliato)

```powershell
.\Build-Linux-ISO.ps1
```

Lo script sceglie in automatico **WSL2**, poi **Docker**, altrimenti la **build nativa Windows**. Per forzare una modalità: `.\Build-Linux-ISO.ps1 -Mode NativeWindows` (oppure `WSL`, `Docker`).

Requisiti della build nativa (`build/build-win-native.py`):
- **Python 3.10+**
- **Go 1.24+**
- **zstd**
- **oscdimg.exe** (Windows ADK, Deployment Tools)

Pacchetti Alpine, GRUB per Windows e il compilatore Zig (usato per compilare la GUI per Linux) vengono scaricati e messi in cache automaticamente in `build/.cache_win/` alla prima build.

### Su Linux / WSL2 / Docker

```bash
sudo bash build/build-iso.sh
# oppure
docker build -t tessyclone-builder . && docker run --rm -v "$PWD:/workspace" tessyclone-builder
```

### Test del motore

```bash
go test ./...
```

## Novità della v2 rispetto alla v1 (WinPE)

| | v1 (WinPE) | v2 (Linux) |
|---|---|---|
| Base | Windows PE + .NET 8 | Alpine Linux + Go + C++ |
| Dimensione ISO | ~1,8 GB | ~41 MB |
| Copia | Raw settore per settore (con salto zeri) | Solo blocchi usati (partclone) + multicast con una sola lettura |
| Destinazioni più piccole | No | Sì (copia a livello di file con wimlib) |
| GUID GPT / BCD | Rigenerazione BCD | GUID preservati, BCD valido senza modifiche |
| Disco guasto o bloccato | Ferma la clonazione | Escluso, gli altri proseguono |
| Avvio | BIOS + UEFI | UEFI |
| Driver Intel RST/VMD | Da integrare a mano | Inclusi nel kernel |

## Licenza

Distribuito sotto licenza **MIT**. Vedi [LICENSE](LICENSE).
Le librerie incluse in `gui/third_party` (Dear ImGui, nlohmann/json) sono anch'esse MIT. Gli strumenti di sistema inclusi nella ISO (partclone, wimlib, ntfs-3g, GRUB, kernel Linux) mantengono le rispettive licenze open source.
