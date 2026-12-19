# ZeloDroid Device Identity Matrix

**Document type:** Reference — every device identity value, what it buys, what it costs when wrong, how the ad layer reads it, how the banking layer reads it, and what our own built system currently does.
**Baseline:** Phase 6 run `50472732628`, commit `ad78b22`, 79 checks / 75 passed / 0 hard failures / 4 optional failures.
**Scope:** Golden image on Pixel 7 (panther), Android 14. Values quoted from `infra/profiles/pixel7-a14/profile.json`.
**Language:** Simple Roman Urdu with technical terms kept in English. No colour codes, no abbreviated column labels.

---

## How to read this document

Each identity layer has two tables.

**Table A — the identity value itself**
- **Cheez:** the value an app reads from the phone.
- **Example:** what our Pixel 7 profile carries.
- **Faida:** why keeping this value right helps.
- **Nuqsan:** what happens when it is missing, wrong, or inconsistent.
- **Ads apps:** how an advertising SDK uses it.
- **Bank apps:** how a banking or anti-fraud SDK uses it.

**Table B — our own system**
- **Cheez:** the same value.
- **Humara system:** what the built system already does, is doing at runtime, or can do.
- **Kahan kamzor hai:** the honest weak point that remains today.

A value is only useful when the whole layer is consistent. One wrong field is enough for a server to flag the device.

---

## Layer 1 — Device and build identity

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| Company ka naam | Google | App samajhti hai yeh Google ka phone hai | "Redroid" ya khali likha ho to shak hota hai | Ad ke liye phone ki category | Phone asli hai ya nahi, yeh dekhti hai |
| Brand | google | Model aur company se match karta hai | Brand match na kare to shak | Halka asar | Shak hota hai |
| Model | Pixel 7 | Play Store aur apps is model ko pehchanti hain | Ajeeb model par app "support nahi" keh deti hai | Ad targeting | Asli phone ki jaanch |
| Phone ka andarooni naam | panther | Fingerprint ke saath match | "redroid" ho to seedha pakra jata hai | Nahi dekhti | Haan, dekhti hai |
| Product | panther | OTA aur Play ke liye | Match na kare to shak | Nahi | Halka shak |
| Board | panther | Processor ke saath match | "redroid" board pakra jata hai | Nahi | Haan |
| Hardware | tensor | CPU ki jaanch se match | "goldfish" ya "redroid" ho to pakra jata hai | Nahi | Haan |
| Build fingerprint | google/panther/panther:14/UQ1A.../release-keys | Sab se bari pehchaan, ek hi line mein poori phone | Ek bhi cheez match na kare to server par flag | Fingerprint banane ke liye | Play Integrity se match kar ke dekhti hai |
| Build ID | UQ1A.240205.002 | Android version ke saath match | Galat ID se custom ROM lagta hai | Nahi | Haan |
| Display ID | UQ1A.240205.002 | Build ID jaisa hi hota hai | Dono alag hon to shak | Nahi | Haan |
| Build type | user | Asli retail phone | "userdebug" ya "eng" ho to root wala phone lagta hai | Fraud check | Pakka shak |
| Build tags | release-keys | Asli company ka signed build | "test-keys" ho to custom build lagta hai | Halka | Pakka shak |
| Security patch | 2024-02-05 | Phone update hai | Bahut purana ho to kamzor phone, future date ho to jhoot | Nahi | Risk score |
| Serial number | ZF224K9LQX | System ke andar match | Har phone par same ho to farm lagta hai | Aam app nahi parh sakti | Sirf khaas apps |
| Android version | 14 | Fingerprint aur patch se match | Version mismatch ho to shak | Ad ke liye version | Haan |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| Company, brand, model, codename, product, board, hardware | Boot par system bhar mein set hote hain, aur scoped apps ko buildhook se bhi dikhaye jate hain. Pixel 7 par verified hai. | "ro.hardware" aur "ro.board.platform" runtime par badle nahi ja sakte, is liye native jaanch mein asli value aa sakti hai. |
| Build fingerprint, build ID, display ID, type, tags, security patch | Set hain aur validator inhe aapas mein match karta hai; 75-of-78 wale green run mein pass hote hain. | Keybox na hone ki wajah se Play Integrity in values ko Google se verify nahi kar sakta. |
| Serial number | resetprop se set hota hai aur scoped apps ko hook se dikhta hai. | Allocator har seed se naya serial deta hai aur registry duplicate reject karti hai (W-02). |
| Android version | 14 set hai aur fingerprint se match karta hai. | Sirf Pixel 7 aur Android 14 verified hai; doosre model ya version verify nahi hue. |

---

## Layer 2 — IDs stored inside the phone

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| Android ID | 9774d56d682e549c | Har app ke liye ek stable ID | Har phone par same ho to sab jure hue lagte hain | Fallback ID | Halka asar |
| Bluetooth address | 02:00:00:AA:BB:CD | System ke andar match | Same ho to phone jure hue lagte hain | Nahi | Sirf khaas apps |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| Android ID | Boot par settings mein set hota hai, profile ke hisaab se, aur scoped apps ko hook se milta hai. | Allocator har seed se naya Android ID deta hai aur registry duplicate reject karti hai (W-02). |
| Bluetooth address | Set hota hai aur system ke andar match karta hai. | Aam apps isay parh nahi sakti; sirf native aur root wale parh sakte hain. |

---

## Layer 3 — SIM and phone number

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| IMEI | 356938035643809 | SIM wale phone jaisa lagta hai | Do phone par same IMEI ho to pakra jata hai | Nahi dekhti | Haan, khaas apps |
| MEID | A1000001234567 | CDMA phone jaisa | IMEI se match na kare to shak | Nahi | Haan |
| SIM ki halat | READY | SIM lagi hui hai | SIM absent ho aur number ho to jhoot lagta hai | Country ke liye | SIM swap check |
| Carrier code | 310/260 | T-Mobile America | Country se match na kare to shak | Ad country | Geo check |
| Carrier ka naam | T-Mobile | Code se match | Khali ho to shak | Country | Haan |
| Phone number | +12069610339 | Verification ke liye number | Number baar baar use ho to farm | Halka asar | OTP aur pehchaan |
| SMS policy | auto / session, daily, never | Har phone ko naya number, mulk khud chuna jata hai; daily aur never lease ko hold karte hain | Manually number dalna ghalat ho sakta hai | Halka | Number ki reputation |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| IMEI aur MEID | Scoped apps ko hook se dikhaye jate hain, aur values allocator se profile mein aati hain. | Khaas permission wali apps aur native code asli value parh sakte hain (unscoped apps par hook nahi lagta); allocator duplicate reject karta hai (W-02). |
| SIM ki halat, carrier code, carrier ka naam | Boot par props set hote hain aur scoped apps ko hook se dikhte hain. T-Mobile 310/260 verified hai. | Asli SIM aur modem nahi hai, is liye kuch TelephonyManager calls khali ya null aa sakti hain. |
| Phone number | Naya layer bana: mulk ke hisaab se number aata hai, scoped apps ko line1 dikhta hai. Run 50254596067 mein pass hua. | SMS phone ke inbox mein nahi aata, provider ke paas aata hai; asli provider abhi connect nahi hua, CI mein test provider hai. |
| SMS policy | Automatic country aur teen rotation policies (`session`, `daily`, `never`) ek lease-state ke saath implemented hain; chhe rotation tests pass hote hain (daily reuse aur rollover, never reuse, country change par +44, session release, manual reject). | Asli SMS provider ke liye API key aur country ID chahiye, jo abhi set nahi; device-side SMS inbox provider ke paas rehta hai. |

---

## Layer 4 — Network (WiFi, Bluetooth, proxy)

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| WiFi MAC | 02:00:00:AA:BB:CC | System ke andar match | Aam app ko 02:00:00:00:00:00 hi dikhta hai, is liye duplicate ka asar kam | Nahi | Sirf khaas apps |
| MAC randomization | persistent | Android 10 ke baad ka sahi behaviour | OS aur profile alag ho to shak | Nahi | Network check |
| Bluetooth MAC | 02:00:00:AA:BB:CD | System ke andar match | Same ho to phone jure lagte hain | Nahi | Sirf khaas apps |
| Proxy type, host, port | http / gateway / 8888 | Phone ka internet doosre mulk se nikalta hai | Proxy pakra jaye to bank block kar deti hai | IP dekhti hai | VPN aur proxy check |
| Proxy country | US | GPS, timezone aur number se match | IP, GPS aur timezone alag alag hon to pakka shak | Ad country | Sab se bara shak |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| WiFi MAC aur Bluetooth MAC | Boot par set hote hain aur system ke andar match karte hain. | Aam apps inhe parh nahi sakti; duplicate ka khatra sirf native readers ke liye hai. |
| MAC randomization | Profile mein "persistent" likha hai. | Android ka asli behaviour is setting se enforce nahi hota, is liye mismatch ho sakta hai. |
| Proxy | Boot par local `zeloproxy` daemon (127.0.0.1:18080) chalta hai; endpoint pool file (`infra/proxy/pool.sh`) se per-instance allocate hota hai — country filter, sticky lease, registry duplicate-free, release; upstream credentials aur type (http/socks5) ke saath. `marker:proxy`, `marker:egress` aur `marker:proxy_pool` pass hote hain (W-03/W-04). | Native aur raw socket traffic proxy ko bypass kar sakta hai; exit IP tabhi rotate hota hai jab pool file mein asli provider endpoints hon (CI do local endpoints se selection prove karta hai). |

---

## Layer 5 — Hardware and screen

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| RAM | 8192 MB | Pixel 7 jaisa | 2 GB ho to shak | Ad tier | Halka shak |
| Storage | 128 GB | Model se match | Match na kare to shak | Nahi | Halka |
| CPU type | arm64-v8a | Asli phone ARM hota hai | x86 ho to emulator | Nahi | Pakka shak |
| CPU cores | 8 | Tensor jaisa | 4 ho to shak | Nahi | Halka |
| CPU ka naam | tensor | cpuinfo se match | "redroid" ya "goldfish" ho to shak | Nahi | Haan |
| GPU ka naam | Mali-G710 | Asli GPU | SwiftShader ya ANGLE ho to emulator | Nahi | Pakka shak |
| Screen resolution | 1080x2400 | Model se match | 720x1280 ho to shak | Ad size | Halka |
| Density | 420 | Resolution se match | Match na kare to shak | Nahi | Halka |
| Refresh rate | 90 Hz | Pixel 7 jaisa | 60 ya 120 ho to shak | Nahi | Halka |
| Screen size | 6.3 inch | Model se match | Match na kare to shak | Nahi | Halka |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| RAM aur storage | Props se model ke hisaab se set hote hain. | Kernel ki asli memory aur storage `/proc/meminfo` jaisi jagah se alag dikh sakti hai. |
| CPU type, cores, naam | cpuinfo scrub hota hai aur ARM64 values set hoti hain. | Kuch native readers asli values parh sakte hain. |
| GPU ka naam | ANGLE aur Vulkan patch se asli Mali-G710 dikhaya jata hai. | Neeche asal mein SwiftShader chalta hai, aur `uname` asli kernel dikha deta hai. |
| Screen resolution, density, size | Boot par `wm size` aur `wm density` set hote hain. | Refresh rate Redroid par asli taur par set nahi hota. |

---

## Layer 6 — Sensors and battery

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| 6 sensors | present | Asli phone jaisa | Sensor missing ho to emulator | Halka | Haan |
| Step counter | missing | — | Nahi hai, is liye fitness aur kuch checks fail | Nahi | Halka |
| Sensor noise | a1b2c3d4e5f67890 | Har phone ka apna noise | Sab par same ho to farm | Nahi | Halka |
| Battery level | 87% | Asli jaisa | Hamesha 100% aur charging ho to emulator | Halka | Halka |
| Battery status | DISCHARGING | Asli jaisa | Galat ho to shak | Halka | Halka |
| Battery health | GOOD | Asli jaisa | Galat ho to shak | Nahi | Halka |
| Battery temperature | 28.5 C | Asli jaisa | Ajeeb ho to shak | Nahi | Halka |
| Battery voltage | 4200 mV | Asli jaisa | Ajeeb ho to shak | Nahi | Halka |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| Sensors | Redroid 11 ka mock sensor HAL 10 sensors deta hai, aur values normal lagti hain. | Step counter nahi hai, aur sab phones ka noise ek jaisa ho sakta hai. |
| Battery | Boot ke baad `dumpsys battery` se values set hoti hain. | Reboot ke baad values reset ho sakti hain, aur kuch apps asli battery sysfs parh sakti hain. |

---

## Layer 7 — Advertising ID and security state

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| GAID | 38400000-8cf0-41bd-b23e-10b96e40000d | Ads ke liye pehchaan | Har phone par same ho to farm | Sab se zyada | Nahi dekhti |
| Limit ad tracking | off | Ads normal chalti hain | On ho to ads kam | Haan | Nahi |
| Root status | unrooted | Root check pass | su dikhe to app block | Fraud check | Pakka block |
| Bootloader locked | true | Asli phone | Unlocked ho to custom ROM | Fraud check | Pakka shak |
| SELinux | enforcing | Security on | Asli permissive hai, sirf dikhawa | Nahi | Halka |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| GAID | Profile ki GAID per-app hook se `AdvertisingIdClient` ko milti hai (marker:gaid), aur allocator har seed par naya GAID deta hai. | GMS ke andar ka raw ad-id aur unscoped apps profile se match nahi karte. |
| Root status aur bootloader | Zygisk Assistant su chhupata hai, Hide My Applist Magisk aur LSPosed chhupata hai. | Play Integrity attestation nahi hai, is liye kuch bank apps phir bhi block karti hain. |
| SELinux | `getenforce` scoped apps ko "Enforcing" dikhata hai. | Asli SELinux permissive hai; native read par sach dikh sakta hai. |

---

## Layer 8 — Language, timezone, location

### Table A — identity values

| Cheez | Example | Faida | Nuqsan | Ads apps | Bank apps |
|---|---|---|---|---|---|
| Language | en | App ki zubaan | IP se match na kare to shak | Ad language | Halka |
| Region | US | Mulk | IP se match na kare to shak | Ad country | Halka |
| Timezone | America/Los_Angeles | GPS aur IP se match | Pakistan ka timezone aur US IP ho to shak | Halka | Pakka shak |
| Location | 34.0522, -118.2437 | Local content | GPS aur IP alag hon to shak | Ad location | Mock location pakri jati hai |
| Accuracy | 8 meter | Asli jaisa | Ajeeb ho to shak | Nahi | Halka |

### Table B — our system

| Cheez | Humara system | Kahan kamzor hai |
|---|---|---|
| Language, region, timezone | Boot par props set hote hain aur profile se match karte hain; validator timezone offset ko longitude se match karta hai. | Timezone aur location ko aapas mein match karne wala rule ab enforce hota hai (W-11). |
| Location | Mock provider profile ke coordinates deta hai (marker:location). Scoped app mein `isFromMockProvider()` false aata hai (marker:mock_flag), boot watchdog force-stop ke baad 45s mein restart karta hai (marker:watchdog), aur notification neutral "Device services" hai (marker:notify). | Native code parcel ka mock bit parh sakta hai (Java hook ke bahar); exit IP abhi ek hi upstream se aata hai. |

---

## Cross-layer consistency rules

These rules must always hold together:

1. Fingerprint, Android version, build ID, security patch aur model — sab match hon.
2. Model ke saath RAM, CPU, GPU, screen size aur resolution bhi match hon.
3. SIM carrier, MCC/MNC, number ka prefix aur country — sab match hon.
4. IP, GPS, timezone, language aur number ka mulk — ek hi ho.
5. GAID, Android ID, serial, IMEI aur MAC — har phone par alag hon.
6. Root, bootloader aur SELinux — ek doosre se match hon.

**Our system:** the validator enforces the geography and carrier rules — proxy country = location country = locale region, carrier MCC against the region, the timezone offset against longitude, and the number prefix from the same country — and the 75-of-79 run passes every hard check.
**Weak point:** the pool allocator now assigns and proves a per-instance endpoint from a pool file; the exit IP itself still changes only when that file lists real provider endpoints, because the CI pool uses two local endpoints.

---

## The two checking layers

### Advertising SDKs (AdMob, AppLovin, Unity, Meta)

What they read:
- GAID and the limit-ad-tracking flag.
- Phone model, Android version and screen.
- Language, country and IP address.
- Location, when the permission is granted.
- Root or emulator state, for fraud scoring.

What they do: show ads and measure ad performance. A wrong identity costs ad quality or blocks ads; it does not lock an account.

Our status: the ads probe passes 18 of 18 checks.

### Banking and anti-fraud SDKs (Play Integrity, ThreatMetrix, Sardine)

What they read:
- Play Integrity verdict: is this a genuine Google-certified device.
- Build fields, build tags, bootloader state, root and hooks.
- SELinux, sensors and battery.
- VPN, proxy and mock location.
- IP reputation, location and travel patterns.
- Phone number reputation.

What they do: prevent fraud and protect accounts and money. A wrong identity means a blocked account, a failed OTP or a refused app.

Our status: not ready. Play Integrity cannot pass without the keybox and hardware TEE.

---

## Overall readiness

**For ads and normal apps:** ready. The ads probe is 18 of 18, and the 75-of-79 run is green.

**For banking and anti-fraud apps:** not ready. Banks do not stop at the model name; they check Google's certificate and the key inside the chip. We do not have that key. The owner accepted this limit on 2026-12-19; the verdict stays "not ready for banking" until real keybox and TEE material is supplied.

### What our system has already done

- Built one golden image, installed eight modules, hid root, and hid the tool apps from scoped apps with Hide My Applist.
- Kept the measuring apps (probe, detector, strong detector, ads probe) out of a production image with `install.sh --no-instruments`, and hid them from every scoped target in the lab image.
- Set the build identity, SIM, carrier, sensors, battery, GPU strings, kernel string, the SELinux display layer, location and the phone number; the GAID now reaches apps through the per-app `AdvertisingIdClient` hook.
- Answer `Location.isFromMockProvider()` false inside a scoped app, restart the location provider after a force-stop from a boot watchdog, and keep its notification neutral.
- Verify the app-facing identity end to end: coordinates, GAID and MEID match the profile inside the scoped app, and the allocated number carries the profile country's calling code.
- Allocate a per-instance proxy endpoint from a pool file, keep it sticky, avoid sharing while a free endpoint exists, and prove the daemon runs it (`marker:proxy_pool`) with a real egress request.
- Boot five parallel clones on one runner from the frozen image and the `/data` template, each with its own binderfs and port, in 26–34 s (p95 = max = 34 s), with all ten smoke checks green per device.
- Passed a green 75-of-79 run, including the five-clone scale proof, the pool-allocated proxy and the auto-swapped number.

## Weakness register (file-grounded, 2026-12-18)

This register is the fix queue. Every row names the implementing file, what actually breaks, and the route that closes it. Status stays "open" until a green run proves it closed, or the owner accepts the remaining part as a deployment input or a hardware limit; an accepted row leaves the queue but keeps its row and the acceptance date.

| ID | Weakness | File evidence | What breaks | Fix route | Status |
|---|---|---|---|---|---|
| W-01 | System apna naam properties mein likhta hai | `infra/identity/inject.sh` lines 219-220, 252, 402-404; `BuildHook.java` 105-126 | Koi bhi app `ro.zelodroid.build.host=abfarm-release`, `persist.zelodroid.sensors` aur `persist.zelodroid.line1` parh sakti hai; hook sirf `ro.hardware` chhupata hai | Props ko neutral names ya file config par le jao, aur in keys ko property hook mein mask karo | Closed by run 50291532621: props renamed to `ro.build.host`, `ro.build.user`, `persist.vendor.sensors.calibration` and `persist.vendor.radio.msisdn`, the property hook masks the old prefixes, and the vendor-name check passed (recorded as marker:props, renamed marker:vendor_props) |
| W-02 | Identity static hai, per-instance nahi | `infra/profiles/pixel7-a14/profile.json`; `control-plane/internal/profile` validator | Ek profile se do instance bane to GAID, serial, IMEI, Android ID aur MACs same honge | Allocator jo har instance ko unique ID de; validator duplicate reject kare | Closed by run 50298846333: `control-plane/cmd/profile-template` derives serial, IMEI (fixed Pixel TAC plus Luhn), MEID, Android ID, GAID, both MACs and the sensor seed from a seed, with a JSONL `-registry` that rejects a duplicate and stays idempotent for one seed; the run allocated `7P0K7PDV049T` / `356938033254666`, proved two seeds never collide and one seed reproduces byte-identical output, and `marker:build_identity` passes against the instance profile |
| W-03 | Proxy aadha bana hai | `infra/identity/inject.sh` lines 119-123, 541-545; `service.sh` proxy block | `PROXY_USER` aur `PROXY_PASS` apply nahi hote; `PROXY_TYPE` parha nahi jata, is liye socks5 bhi http ban jata hai; gateway `.1` guess hota hai | Credentials apply karo, type ke hisaab se branch karo, gateway route se lo | Closed by run 50304315789: `infra/proxy/zeloproxy` listens on `127.0.0.1:18080`, sends `PROXY_USER`/`PROXY_PASS` as `Proxy-Authorization` (or the SOCKS5 user/pass handshake), follows `PROXY_TYPE` for an http or socks5 upstream, keeps the route-then-subnet gateway resolution, and its boot self-test passed on the first attempt against a tinyproxy that requires BasicAuth |
| W-04 | Proxy ka check traffic prove nahi karta | `infra/modules/verify.sh` marker:proxy; workflow tinyproxy step | Sirf setting match hoti hai; tinyproxy log khaali raha; native aur raw socket traffic bypass karta hai | Proxy ke through ek egress probe chalao aur asli pool endpoint do | Closed by run 50315403403: the probe app's own HTTPS request goes through the platform proxy (`proxy_selected=HTTP @ 127.0.0.1:18080`, `proxy_egress=ok code=404` on the test path) and the daemon log records `tunnel example.com:443`; `marker:egress` requires both. Pool part added by run 50451526386: `infra/proxy/pool.sh` assigns a per-instance endpoint from a pool file with a country filter, a sticky lease, a duplicate-free registry and release; `marker:proxy_pool` proves the daemon runs the allocated endpoint (`gateway -> 172.17.0.1:8889`, `self_test=ok`), and the selected endpoint's log records the egress. CI uses two local endpoints with different credentials; a real provider export plugs in via `ZELO_PROXY_POOL`, and the exit IP rotates as soon as it lists real endpoints |
| W-05 | Number aur SMS sirf provider tak hai | `infra/sms/allocate.sh`, `inbox.sh`, `release.sh`; workflow | Sirf mock provider test hua; `rotate daily/never` parha nahi jata; device stop par release nahi; SMS device inbox mein nahi aata; number sirf scoped apps ko dikhta hai | Asli provider connect, rotate implement, lifecycle release, aur scoped-app number channel | Closed by run 50339350148 for the in-repo part: `allocate.sh` reads `session`, `daily` and `never`, keeps a durable lease state (`--state`), reuses the lease within the policy window and releases the old number through `release.sh` when it rotates; `test_rotate.sh` proves daily reuse, daily rollover with release, never reuse across dates, a country change to a `+44` lease, session rotation with release, and manual rejection (6/6 pass); `release.sh --state` clears the lease and the workflow releases on stop. The remaining two halves — a real provider key (`SMS_API_KEY`, `SMS_COUNTRY_ID`) and a modem-side SMS inbox — are owner-accepted deployment inputs (2026-12-19), so the row leaves the fix queue |
| W-06 | Location ka mock flag khula hai | `mocklocation/MockService.java`; manifest label; `verify.sh` marker:location | `isFromMockProvider()` true deta hai; service force-stop par band ho jati hai; notification "ZeloDroid location" dikhti hai | App-level check, service watchdog, aur neutral notification | Closed by run 50331437421: the scoped BuildHook answers `Location.isFromMockProvider()` (and the hidden `isMock()`) false, so `marker:mock_flag` reads a normal fix; a root boot watchdog re-asserts the appops row and restarts the service within 45s of an `am force-stop` (`marker:watchdog`); the foreground notification is titled `Device services`, the branded channel is gone (`marker:notify`), and the app label and FGS subtype are neutral. The Java hook covers scoped apps; a native reader of the parcel's mock bit is outside it |
| W-07 | BuildHook ki coverage adhoori hai | `BuildHook.java` | `Settings.Secure.ANDROID_ID`, `getSerial`, IMEI/MEID/IMSI aur package enumeration hook nahi | In methods ke hooks add karo aur enumeration filter karo | Closed by run 50318170768: the module answers `Build.getSerial`, `Settings.Secure android_id`, `getImei`/`getMeid`/`getDeviceId`/`getSubscriberId`, and filters `getInstalledPackages`, `getInstalledApplications` and the intent queries; the identity module publishes `persist.vendor.android_id` and a 15-digit `persist.vendor.radio.imsi`; `marker:hooks` matches serial/IMEI/Android ID to the instance profile and requires `tools_in_list=0` |
| W-08 | Attestation aur hardware limits | `install.sh` keybox path; strongdetect flags | Keybox aur TEE nahi (Play Integrity STRONG fail), Widevine L1 nahi, SELinux sirf dikhawa, `uname` asli kernel, `/proc/meminfo` asli RAM | Keybox aur TEE sirf hardware se aate hain; baqi ke liye kernel aur meminfo hooks | Owner-accepted (2026-12-19): keybox and hardware TEE material is owner-supplied and not in the repo, so Play Integrity STRONG, banking attestation and Widevine L1 stay out of scope until it is provided; `uname` and `/proc/meminfo` remain documented hardware limits. The row leaves the fix queue |
| W-09 | Lab ke instrument apps image mein hain | Workflow install steps; HMA config | `com.zelodroid.detect`, `strongdetect`, `adsprobe` aur `sensorprobe` package list mein dikhte hain | Production image se nikal do ya HMA ki hide list mein dalo | Closed by run 50327441336: a production image is built with `install.sh --no-instruments`, which installs and scopes none of the probe, detector, strong detector or ads probe; in the lab image the HMA `zelodroid-tools` template now also lists `com.zelodroid.detect`, `com.zelodroid.strongdetect`, `com.zelodroid.adsprobe` and `com.zelodroid.sensorprobe`. `hide:instruments` proves the probe cannot see the detector, strong detector or ads probe, and `hma:config` asserts all four are in the template. The probe itself is exempt from the in-process check because Android always lets a process see its own package; the template assertion covers its hiding from every other target, and `marker:hooks` stays at `tools_in_list=0` |
| W-10 | Verification gaps | `infra/modules/verify.sh` | Number sirf probe se, proxy sirf setting se, location sirf dumpsys se check hoti hai; duplicate ID aur vendor props ka koi check nahi | App-level checks aur duplicate-ID check | Closed by run 50334317210: `marker:gaid` compares the ads probe's GAID with the instance profile after the per-app `AdvertisingIdClient$Info.getId()` hook fed by `persist.vendor.advertising.id`; `marker:location_app` compares the fix the scoped app receives with the profile coordinates; `marker:number_country` checks the allocated number's calling code against `SMS_COUNTRY`; `marker:hooks` also matches MEID. Duplicate IDs are proven in the identity allocation step (same-seed byte-identical output, cross-seed diffs for serial, IMEI, Android ID, GAID and both MACs, registry duplicate rejection), vendor props by `marker:vendor_props`, and the proxy by `marker:egress` since W-04. Remaining outside the check map: an unscoped app and GMS's own raw ad-id store |
| W-11 | IP, GPS, timezone aur number ka rule nahi | `config/profile-schema.json`; `control-plane/internal/profile` validator | Mismatched profile bhi validate ho jati hai | Cross-field rule: proxy country = location country = number prefix = timezone | Closed by run 50322779297: the validator now requires `network.proxy.country_code`, `location.country_code` and `locale.region` to agree, checks a known carrier MCC against the region, and requires the IANA timezone offset to sit within ±4h of `longitude/15`; unit tests cover the proxy, timezone and carrier mismatches, and the workflow validator step passes on both profiles. The rented number's prefix follows the same country because the allocator derives it from these fields |
| W-12 | Scale aur operations lab level par | Workflow; one-minute plan document | Instance 10 minute leta hai, ek worker par ek device, fixed port 5555, phone ephemeral, vold strikes | Frozen image plus data template plus multi-instance | Closed by run 50472732628: one runner, one frozen image, one module-installed `/data` template, **five parallel clones** — each with its own binderfs (`/dev/binderfs-fN`), its own port (5556–5560), and a fresh identity bundle written before boot. Boot times 26/31/34/33/34 s, **p95 = max = 34 s** (under 60 s), all five serial / Android ID / model / IMEI / GAID / line1 / timezone matches, five unique identities, a 1.36 MB frame each, and ten smoke checks per device. The same run also removed vold's `reboot_on_failure` from the image so a bad fstab read can no longer kill the container. Twenty devices are the next unit: four such servers, or one 32–64 GB host, using the same image, template and identity path |

### Accepted limits, not in the fix queue

These are owner-accepted or hardware limits, kept here so they are not forgotten:

1. Camera real feed is absent; only the app-facing flags are faked.
2. NFC adapter stays null; feature is declared only.
3. Step counter is absent from the mock sensor HAL.
4. Keybox and hardware TEE are absent (W-08); owner-accepted on 2026-12-19, and banking / Play Integrity STRONG stays unsupported until the material is supplied.
5. The real SMS provider key (`SMS_API_KEY`, `SMS_COUNTRY_ID`) and the modem-side SMS inbox are owner-supplied deployment inputs (W-05); owner-accepted on 2026-12-19.

With W-05 and W-08 accepted, W-12 (scale and operations) is the only open register item.

### The three mistakes that get a phone caught

1. The same GAID, serial or IMEI on many phones.
2. A US IP together with a Pakistani timezone or GPS point.
3. A visible mock location flag and a visible proxy.

---

## How to keep this document updated

This file is the reference for every future identity change. Update it in the same commit as the change:

1. **When a new identity field is added:** add a row to the layer's Table A and a matching row to Table B, even if the system does not support it yet. In Table B write "not implemented yet" in the weak-point column.
2. **When a field becomes verified:** update the "Humara system" cell with the run id and the check name that proved it.
3. **When a weakness is closed:** keep its register row, set Status to "closed by run <id>", and never delete the row.
4. **When a new checking layer is studied:** add a subsection under "The two checking layers" rather than modifying the existing two.
5. **Never shorten the tables.** A missing row is how a gap gets forgotten.
6. **Keep the baseline line at the top current.** Update the run id and the check counts after every green run.

---

## Change log

| Date | Change | Run and commit |
|---|---|---|
| 2026-12-18 | Document created with all eight identity layers, the per-layer system status, the consistency rules, the two checking layers and the open weaknesses. | 50254596067 / 79db05b |
| 2026-12-18 | Added the twelve-item file-grounded weakness register (W-01 to W-12) with file evidence and fix routes, plus the accepted-limits list. | Audit only, no run |
| 2026-12-18 | W-01 closed: the vendor name was removed from the property space, old prefixes are masked in the property hook, and a vendor-name check was added. | 50291532621 / 351b4d4 |
| 2026-12-18 | W-02 closed: every per-device value is derived from a seed with a duplicate-rejecting registry, and the run uses the instance profile end to end. | 50298846333 / cc77a85 |
| 2026-12-18 | W-03 closed: a local proxy daemon carries the upstream credentials and type, the framework proxy points at it, and its boot self-test passed against a credentialed upstream. | 50304315789 / e1fb49d |
| 2026-12-18 | W-04 closed: the probe's own HTTPS request is proven through the platform proxy by its response and the daemon's tunnel line; a real pool endpoint remains a limit. | 50315403403 / 108901b |
| 2026-12-18 | W-07 closed: the scoped module now answers serial, Android ID, IMEI/MEID/IMSI and filters package lists, with `marker:hooks` proving the profile match. | 50318170768 / 881f107 |
| 2026-12-18 | W-11 closed: the validator rejects a profile whose proxy country, location, locale region, carrier MCC and timezone offset do not describe one place. | 50322779297 / ec48733 |
| 2026-12-18 | W-09 closed: a production image installs none of the measuring apps (`--no-instruments`), and the lab image hides the detector, strong detector, ads probe and probe from every scoped target through the HMA template. | 50327441336 / b34e5c0 |
| 2026-12-18 | W-06 closed: scoped apps read `isFromMockProvider()` false, a boot watchdog restarts the provider after a force-stop, and the foreground notification, app label and FGS subtype carry no vendor branding. | 50331437421 / 5af1991 |
| 2026-12-18 | W-10 closed: the app-facing identity is verified end to end — profile coordinates, GAID and MEID inside the scoped app, and the number's calling code against the profile country. | 50334317210 / 072bc7d |
| 2026-12-18 | W-05 rotation part closed: `session`, `daily` and `never` run against a durable lease state, old numbers are released on rotation, and six rotation tests pass. | 50339350148 / 0809a9a |
| 2026-12-19 | W-05's external halves (real provider key, modem inbox) and W-08 (keybox/TEE) marked owner-accepted, so they leave the fix queue; W-12 is the only open item. | Owner decision, no run |
| 2026-12-19 | W-04 pool part closed: `infra/proxy/pool.sh` allocates a per-instance endpoint (country filter, sticky lease, registry, release), `marker:proxy_pool` proves the daemon ran it, and the selected endpoint recorded the egress; CI uses two credentialed endpoints. | 50451526386 / 80d260b |
| 2026-12-19 | W-12 multi-instance part closed: a ~989 MB module-installed `/data` template boots a second instance with a fresh identity in 11 s on port 5556, with serial, Android ID, model and a frame all verified; the image is still built per run and the 20-instance p95 is not measured. | 50455172175 / 725acea |
| 2026-12-19 | W-12 image part closed: the built image is cached by a hash of its build inputs and restored in 24 s (`image_cache=hit build_skipped=yes`), so a later attempt does not rebuild; the cache is branch-scoped and the base digest is not pinned. | 50456432659 / bc6a815 |
| 2026-12-19 | W-12 closed with the single-server scale unit: five parallel clones on one runner, one image, one `/data` template, per-clone binderfs and fresh identity, boot 26–34 s, p95 = max = 34 s, all ten smoke checks green, five unique identities; vold's `reboot_on_failure` removed so a bad fstab read cannot kill the container. | 50472732628 / ad78b22 |