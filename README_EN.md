# Position Monitor (English)

> [🇰🇷 한국어](README.md) | English

> Multi-exchange hedge position monitor with portfolio dashboard and close tools.

> ⚠️ **This app is no longer read-only.** Unlike earlier versions it contains **code that places real orders** (manual close, gradual close, auto-close rules).
> - For monitoring only, **read-only API keys** are still enough. With read-only keys the close buttons and auto rules are rejected by the exchange and no order goes through (Hyperliquid / Lighter have no read-only keys — see [API keys](#api-keys)).
> - To use the close features you need **keys with trade permission**. With trade-enabled keys, pressing a close button or an auto rule meeting its condition **sends real market/limit orders.** No feature needs withdrawal permission — **never enable it.**
> - **A new auto-close rule is enabled the moment you save it** (default action: close + alert). When its condition is met it sends a full close order with no confirmation dialog — while trying things out, save rules disabled or with the alert-only action.

A desktop app (Wails + React) that connects to 12 crypto exchanges with your API keys and provides:

1. **Hedge pairs** — automatic spot↔futures matching across exchanges (e.g. Upbit BTC spot vs Binance BTC short)
2. **Unmatched positions** — single-leg positions that broke a hedge, with PnL
3. **Balance dashboard** — total assets (USD/KRW), 24h change, cumulative return, BTC chart, asset distribution
4. **Close (needs trade-enabled keys)** — immediate close and gradual close of hedge pairs / unmatched positions; pause, resume or cancel running tasks. See [Close](#close-needs-trade-enabled-keys)
5. **Auto-close rules (needs trade-enabled keys, starts with zero rules)** — see [Auto-close rules](#auto-close-rules)
6. **History** — close records, stats, daily PnL
7. **Settings** — exchange connection status, Telegram switch, voice switch, Excel / Google Sheets export
8. **Telegram liquidation alerts (optional, off by default)** — liquidation proximity + ADL / forced liquidation + position vanished / dropped. See [Telegram liquidation alerts](#telegram-liquidation-alerts-optional)
9. **Voice alerts (optional, macOS only)** — see [Voice alerts](#voice-alerts-optional-macos-only)

The hedge pairs table shows the liquidation price for Binance, Bybit, OKX, Gate, Bitget and Hyperliquid futures. Its mark/liquidation prices use 2 decimals at ≥ 0.1 and 5 decimals below 0.1 (ultra-low prices: 3 significant digits); quantities in the position tables use 2 decimals (tiny quantities: 3 significant digits).

Besides read methods (ticker / orderbook / balance / position), the exchange adapters include **order / cancel / fill-query methods**. There is no withdrawal or transfer code.

## Supported exchanges (12)

Korean: Upbit, Bithumb
Overseas (spot + futures): Binance, Bybit, OKX, Gate, Bitget, KuCoin, MEXC, HTX
DEX (futures only): Hyperliquid, Lighter

## Stack

- Backend: Go 1.25 + [Wails v2.12](https://wails.io)
- Frontend: React 18 + TypeScript 5 + Vite 5 + Tailwind CSS v4 + Zustand
- DB: SQLite (modernc.org/sqlite, WAL mode) — local snapshots / close history / rules / alert toggles
- Build: `wails build` → macOS `.app`

## Quick start

### Prerequisites

- Go 1.25+
- Node 18+
- [Wails CLI](https://wails.io/docs/gettingstarted/installation): `go install github.com/wailsapp/wails/v2/cmd/wails@latest`

### Setup

```bash
git clone https://github.com/londonpotato1/position-monitor.git
cd position-monitor

# 1. Copy config templates
cp config.yaml.example config.yaml
cp .env.example .env

# 2. Edit .env — fill in your API keys (monitoring only: read-only keys / with close features: trade-enabled keys, see "API keys" below)
# 3. Edit config.yaml — set `enabled: true` for exchanges you have keys for

# 4. Build the app
wails build

# 5. Run
open build/bin/position-monitor.app
```

For development with hot reload:

```bash
wails dev
```

## API keys

The permissions you need depend on the features you use.

| Use | Permissions to enable |
|---|---|
| Monitoring, dashboard, alerts only | read account / balances, read positions, read tickers / orderbooks (**read-only**) |
| Manual close, gradual close, auto-close rules | the read permissions above + **spot / futures trading** |
| Any feature | **withdrawal / transfer are never needed — keep them OFF** |

If you do not plan to use the close features, read-only keys are the safest choice.

DEX keys work differently: Hyperliquid `HYPERLIQUID_PRIVATE_KEY` and Lighter `LIGHTER_PRIVATE_KEY` are used to sign orders and may control the whole wallet. There is no read-only variant, so with these keys the close features really place orders, not just monitoring. Prefer the API-only wallet / API key the exchange offers.

`.env` is a plain key=value file at the project root. **Variable names must use the `_API_KEY` / `_API_SECRET` form** (e.g. `BINANCE_API_KEY=...`).

```bash
BINANCE_API_KEY=your_api_key
BINANCE_API_SECRET=your_api_secret

BYBIT_API_KEY=...
BYBIT_API_SECRET=...
# ... same pattern for every exchange
```

DEX exchanges use special formats:
- `HYPERLIQUID_WALLET_ADDRESS` + `HYPERLIQUID_PRIVATE_KEY`
- `LIGHTER_ACCOUNT_INDEX` + `LIGHTER_PRIVATE_KEY` + `LIGHTER_API_KEY_INDEX`

**Backward-compat aliases**: shorter forms like `BINANCE_SECRET` auto-alias to `_API_SECRET`. The `_KEY` side has no aliases — **always use `_API_KEY` explicitly**.

See [`.env.example`](.env.example) for the full list.

Keep API keys in `.env` (or environment variables) only. If `config.yaml` contains an API key / secret / passphrase the app refuses to start (`config security violation`). A malformed `config.yaml` also stops the app at startup.

### Security recommendations

1. **Only the permissions you need** — withdrawal / transfer always OFF; trading OFF unless you use the close features
2. **IP whitelist** on the exchange — required if you enable trading
3. **macOS FileVault** ON
4. **Rotate keys** every 3-6 months

## How it works

- The app polls each enabled exchange every `position.refresh_interval` seconds (default 5s)
- Spot balances and futures positions are matched by coin symbol — same coin, opposite direction → hedge pair
- Unmatched legs (only one side present) appear in the Unmatched tab
- The Balance Dashboard aggregates USD value across exchanges using a live USDT/KRW rate (Upbit → Bithumb fallback)
- Daily snapshots, close history, rules and alert toggles are stored locally in `data/` (SQLite); logs go to `logs/` (both are git-ignored)

## Close (needs trade-enabled keys)

The close buttons in the hedge pairs / unmatched tables go through a confirmation dialog and then place **real orders**. With read-only keys the exchange rejects them.

- **Immediate close**: overseas futures use reduce-only market orders; Korean spot sells use a limit order at best bid × 0.98. Korean↔overseas pairs run sequentially (Korean leg first); overseas↔overseas pairs send both legs at once
- **Only one leg filled**: for overseas↔overseas pairs the filled leg is reverted with retried rollback orders (`rollback_retries`). Orders whose result cannot be confirmed are not re-sent automatically; a `[MANUAL]` warning (log, plus Telegram if enabled) asks you to check by hand
- **Gradual close**: closes in chunks. Hedge pairs accept a threshold (%) (0 = start now). Running tasks can be paused / resumed / cancelled in the UI
- **close_walk** (off by default): sizes the close by walking the orderbook. Enable with `close_walk.enabled: true` in `config.yaml`
- Unmatched closes are blocked when the orderbook-walk average price is worse than the best price by more than `maxSlippagePct` (default 0.3%)

## Auto-close rules

In the Rules tab you set a condition (PnL %, PnL USD, funding rate, hold time, trailing stop) and an action (close / alert / close and alert); rules are evaluated every 10 seconds.

- There are no rules at first, so nothing happens until you create one
- **A new rule is enabled as soon as you save it, and its default action is "close and alert".** When the condition is met a real close order goes out without a confirmation dialog — double-check the condition and action before saving
- A failed close is retried after a 5-minute cooldown
- Rules are stored in `data/rules.db`

## Telegram liquidation alerts (optional)

Each futures-short row in the hedge pairs table and each futures (short/long) row in the unmatched table has an alert ON/OFF toggle. Only rows you turn ON send alerts, to your own Telegram bot. The alerts themselves never place orders. Off by default (except auto-on below). Alert text is in Korean.

- **Auto-on (3,000 USDT)**: for Binance / Bybit / Bitget USDT perpetual positions, the alert turns on automatically once the position size (quantity × mark price) exceeds 3,000 USDT — including rows you turned off by hand earlier
- An auto-enabled alert turns off automatically when the size is below 3,000 USDT by both mark price and entry price (entry price is checked too, so a long that fell in price is not switched off while it is at risk). If a drop alert is due or a "watch unavailable" follow-up is still pending, that alert goes out first
- If you turn an auto-enabled alert off by hand, it is not turned on again automatically. Once the position is confirmed gone (two consecutive fresh snapshots), that block is lifted and the next position on the symbol is eligible again
- Auto on / off is logged only (no Telegram message) and only runs while Telegram alerts are deliverable (switch on + keys present)
- Click the "포지션 규모 (USDT)" (position size) header in the hedge pairs and unmatched tables to sort by size ascending / descending (rows without a size, e.g. OKX / Gate, are blank and always last)

- Supported exchanges: Binance, Bybit, OKX, Gate, Bitget, Hyperliquid
- Distance to liquidation: 100 / 80 / 70 / 60 / 50% once on entry; while in the tier, 40% repeats every 4h, 30% every 1h, 15% every 15m, 5% every 2m. A separate alert when the estimated liquidation price is reached/exceeded
- Adverse move vs entry (shorts: rise, longs: drop): 20 / 30 / 40%
- **ADL / forced liquidation** (Binance, Bybit private WebSocket): regardless of toggles, at most once per 60 s per exchange / symbol / kind
- **Position vanished / dropped**: once when the futures size of an ON key is 0 on two consecutive snapshots or drops by 20% or more (skipped while this app is closing that position or within 60 s after, and when an ADL / forced liquidation for it was already alerted within 60 s)
- Urgent alerts (≤15% tiers, reached/exceeded, rise alerts) are sent 10 times, 1 second apart
- Status messages: each time monitoring starts, one "monitoring started (N ON)" message listing the ON rows (once at least one row is ON). If a position cannot be checked (data older than 30 s, or exchange disconnected / fetch failed) for over 60 s, one "watch unavailable" message, then one "watch recovered" when it is back or one "watch ended" if the position is gone. Tier state is in memory only, so after an app restart the current tier is alerted once again
- Toggles are stored in `data/liq_alerts.db`

To enable:

1. Set `telegram.enabled: true` in `config.yaml`
2. Set `TELEGRAM_BOT_TOKEN` and `TELEGRAM_CHAT_ID` in `.env`
3. Restart the app (the token / chat ID are read only at startup), then turn ON the alert for the rows you want in the hedge pairs / unmatched tables

The Telegram switch in Settings turns alerts on/off while the app runs (saved to `config.yaml`; the token / chat ID are never saved there). Close results, rollbacks and `[MANUAL]` warnings are also sent to the same bot while Telegram is on.

If a row is ON but alerts cannot be delivered (switch off / missing keys), the hedge pairs table shows a banner with the reason.

## Voice alerts (optional, macOS only)

When an alerted position gets close to liquidation, or an ADL / forced liquidation happens, the app also plays sounds on this Mac (`/usr/bin/afplay`).

- The wav clips must be in `~/voice-alert/clips_liq/`. Download the [clip pack from Releases](https://github.com/londonpotato1/position-monitor/releases/tag/voice-clips-20261129) and run `unzip clips_liq_20261129.zip -d ~/voice-alert` (synthetic Korean speech, about 130MB download)
- You can replace them with your own recordings. See [`internal/services/liq_voice.go`](internal/services/liq_voice.go) for the file naming
- Without the clips the voice part is silently skipped (a warning in the log only); Telegram alerts are unaffected
- Liquidation-proximity voice only runs while Telegram alerts are deliverable (switch on + keys present)
- The position-dropped voice speaks at most once per 10 minutes per position; vanished / dropped repeat twice (ADL / forced liquidation five times). If the spot on the hedge's paired spot exchange also fell by at least 80% of the futures drop (including spot sold first and futures reduced within 2 minutes), it is treated as a normal close by another bot and the dropped voice is skipped. It still speaks if the paired spot exchanges changed or the spot fetch failed. Telegram drop alerts are sent every time regardless
- Toggle in Settings (on by default, saved to `data/voice_alert.json`)
- On non-macOS systems playback fails and is only logged

## Excel / Google Sheets export (optional)

- **Excel**: download an `.xlsx` from Settings
- **Google Sheets** (off by default): set the service-account JSON file path and spreadsheet ID under `google_sheets` in `config.yaml` and `enabled: true`. The service-account JSON is a secret — keep it outside the repository or follow the `credentials*.json` name pattern in `.gitignore`

## Orders this app places / what it does not do

It places orders (only with trade-enabled keys):

- when you run a close / gradual close
- when an auto-close rule you created meets its condition
- when one leg of such a close filled and the other did not (rollback)

It does not:

- open new positions (rollback orders only restore the state before a one-sided close)
- change leverage / position mode
- withdraw or transfer funds

The only data the app sends outside the exchanges goes to the optional Telegram bot (yours) and Google Sheets (your spreadsheet).

## License

MIT — see [`LICENSE`](LICENSE).

## Disclaimer

This software is provided as is. It can place real orders. You are responsible for the security of your API keys, the accuracy of any data displayed, the outcome of closes and auto rules, and any decisions you make based on it. The authors are not liable for trading losses, lost data, or anything else. Try the close features with a small size first before using trade-enabled keys.
