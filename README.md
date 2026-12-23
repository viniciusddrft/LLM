# llama.cpp local — RX 7600 (8 GB) + Ryzen 7 5700G + 32 GB

Configurado em 2026-12-01. llama.cpp `llama.cpp-vulkan-git b12901.r11` (commit `06fa894b15`), backend Vulkan (RADV NAVI33).

## Uso rápido

```bash
llm                    # PAINEL (teclado ou mouse): escolhe modelo + raciocínio e abre no harness (~/Meus projetos/harness); carregar/descarregar, router, log
llm harness ornith-1.5-9b high   # abre o harness direto no modelo (liga o router e pré-carrega)
llm start              # sobe o router em http://127.0.0.1:9931 (nenhum modelo carregado ainda)
llm status             # o que está carregado + VRAM
llm load gemma4-26b-a4b   # pré-carrega e espera ficar pronto
llm unload             # tira o modelo da VRAM (router continua no ar)
llm stop               # derruba tudo
llm logs               # log ao vivo (inclui pp/tg e aceitação do MTP de cada requisição)
```

**Trocar de modelo**: basta pedir outro `model` (no harness: `/model`). O router
(`--models-max 1`) descarrega o atual e carrega o novo sozinho (7-20 s; 27B ~20 s).
Depois de 30 min ocioso o modelo sai da VRAM sozinho (`sleep-idle-seconds`).

**Ollama e llama.cpp disputam os mesmos 8 GB.** Não use os dois com modelo carregado ao mesmo tempo.
`llm` é um programa em Go só com a stdlib (fonte em ~/Meus projetos/llm/src, binário em ~/Meus projetos/llm/bin/llm, symlink em ~/.local/bin). A pasta do projeto é descoberta pelo próprio binário (`<pasta>/bin/llm`), mas os caminhos dos modelos no `models.ini` são absolutos. Recompilar: `cd ~/"Meus projetos/llm/src" && go build -o ../bin/llm .`. O antigo ~/Meus projetos/llm/llm.sh continua funcionando (mesmo pidfile/log). Se o `ollama ps` mostrar modelo carregado, o `llm start` pergunta se pode descarregá-lo do Ollama antes de subir.
A descrição de cada modelo no menu vem da linha `; menu:` logo abaixo da seção dele no models.ini.
Modelo com `fit = off` também tem `; vram: N` (MiB que ele ocupa carregado). Se sobrarem menos de 500 MiB, o `llm` avisa e pergunta antes de carregar. Mudou `ctx-size`, `ubatch-size` ou quant? Meça de novo. Trocar de modelo por dentro do harness (`/model`) não passa por essa checagem.
(O serviço `ollama` pode ficar ativo; ele só ocupa VRAM quando algum cliente o chama.)

Arquivos:
- `models.ini` — presets do router: uma seção por modelo, cada flag comentada
- `models/` — symlinks com nome legível para os blobs do Ollama (`/home/ollama-models/blobs`). Nada copiado/movido.
- `models/extras/` — projetores de visão (mmproj) e o drafter MTP do Gemma
- `pi-add-llama-cpp.py` — (re)gera o provider `llama-cpp` no `~/.pi/agent/models.json` (rode com o Pi fechado)

## Modelos

| id (router / Pi) | origem (Ollama) | arquitetura | quant | tamanho | onde roda |
|---|---|---|---|---|---|
| `ornith-1.5-9b` | ornith-1.5:9b | qwen35 denso 9B | Q4_K_M | 5,2 GiB | 100% GPU |
| ~~`bonsai-2-9b`~~ **removido em 2026-12-08** | bonsai-2:9b | qwen35 denso 9B (ternário) | Q2_0 | 2,4 GiB | 100% GPU |
| `gemma4-26b-a4b` | **HF** `unsloth/gemma-4-26B-A4B-it-qat-GGUF` (QAT) | gemma4 MoE 128x2,6B (8 ativos) | QAT UD-Q4_K_XL | 13,3 GiB | densas na GPU, parte dos experts na CPU + drafter MTP (fit-target 1792) |
| `gemma4-e4b` | **HF** `unsloth/gemma-4-E4B-it-GGUF` (substitui gemma4:latest) | gemma4 E4B (~8B, PLE na RAM) | **Q8_0** | 7,6 GiB | 100% GPU (só 4,9 GB; embeddings por camada na RAM) + MTP |
| `flint-40b` | flint:latest | flint MoE 39,8B (256 exp, 6 ativos) | NVFP4 | 21,3 GiB | densas na GPU, maioria dos experts na CPU |
| ~~`qwen3.8-27b`~~ **removido em 2026-12-07** (substituído pelo `qwen4-35b-a3b`) | qwen3.8:latest | qwen35 denso 27B | Q4_K_M | 15,7 GiB | ~metade GPU / metade CPU + MTP |
| `qwen3.6-27b` | qwen3.6:27b-iq4_xs | qwen35 denso 27B (Unsloth) | IQ4_XS | 14,6 GiB | ~metade GPU / metade CPU + MTP |
| ~~`inkling-2-mini`~~ **removido em 2026-12-08** (+ o UD-Q4_K_XL do HF que nenhum preset usava) | inkling-2-mini:26b-a5b | inkling2_loop MoE 128x1,8B (8 ativos) | IQ4_NL | 16,4 GiB | densas + parte dos experts na GPU, **`--no-op-offload`** |

### Não carregam no llama.cpp (blobs no formato próprio do Ollama)

| Ollama | erro | equivalente no HF (não baixado) |
|---|---|---|
| gemma4:latest (E4B) | `wrong number of tensors; expected 2131, got 720` (visão+áudio embutidos no mesmo GGUF) | `unsloth/gemma-4-E4B-it-GGUF` → `gemma-4-E4B-it-UD-Q4_K_XL.gguf` (5,13 GB) + opcional `mtp-gemma-4-E4B-it.gguf` (99 MB) |
| qwen3.6:latest (35B-A3B MoE) | `qwen35moe.rope.dimension_sections has wrong array length; expected 4, got 3` | `unsloth/Qwen3.6-35B-A3B-GGUF` → `UD-Q4_K_XL` (22,4 GB) ou `UD-IQ4_XS` (17,7 GB); há variante com MTP: `unsloth/Qwen3.6-35B-A3B-MTP-GGUF` |
| qwen3.6:27b, qwen3.6:27b-q8_0 | mesmo erro do rope | desnecessário: o `qwen3.6:27b-iq4_xs` (Unsloth) já é o mesmo modelo e funciona. Q8_0 (28,6 GB) não cabe com folga em 31 GiB de RAM |

O erro do rope não tem remendo por flag (`--override-kv` não aceita arrays).

## Configuração escolhida e por quê

Regras gerais (seção `[*]`): `flash-attn on`, KV cache `q8_0`, `parallel 1`, sem mmproj (texto apenas).

**Margem de VRAM**: medida no sysfs (`mem_info_vram_used`, inclui o desktop ~820-960 MiB),
com prompt de ~16k tokens processado e 600 tokens gerados. Escolhi contextos que deixam
**~800 MiB livres** em vez de 500: o próprio desktop oscilou ~150 MiB durante os testes, e
VRAM no limite já derrubou o Hyprland (2026-11-30). Os limites de 500 MiB estão anotados abaixo.

| modelo | ctx | KV | -ub | GPU | margem real | pp (prompt 16k) | tg |
|---|---|---|---|---|---|---|---|
| ornith-1.5-9b | 80k | q8_0 | 512 | tudo | 827 MiB | 862 t/s | 45,8 t/s |
| bonsai-2-9b (removido) | 224k | q8_0 | 512 | tudo | 816 MiB | 1056 t/s | 75,7 t/s |
| gemma4-26b-a4b (QAT) | 64k | q8_0 | 2048 | fit-target 1792 + MTP | 1003 MiB | 502 t/s | 37,5 t/s |
| gemma4-e4b (Q8_0) | 48k | q8_0 | 256 | tudo + MTP | 923 MiB | 1827 t/s | **88 t/s** |
| flint-40b | 64k | q8_0 | 2048 | fit-target 768 | ~840 MiB | ~400 t/s | 31,9 t/s |
| qwen3.8-27b | 32k | q8_0 | 2048 | fit-target 1024 + MTP | 941 MiB | 139 t/s | 7,5 t/s |
| qwen3.6-27b | 32k | q8_0 | 2048 | fit-target 1024 + MTP | 825 MiB | 160 t/s | 7,2 t/s |
| inkling-2-mini (removido) | 64k | q8_0 | 512 | fit-target 1024, sem drafter | 1127 MiB | 53 t/s (prompt 11k) | 12,2 t/s |
| qwen4-35b-a3b | **256k** | q8_0 | 512 | fit-target 1280 + MTP | ~1300 MiB | 72 t/s (prompt 11k) | 13,8 t/s |

(*) No fim da carga há um pico transitório de ~500 MiB (<0,2 s; buffer de compute alocado
2x por um instante) — margem mínima nesse instante: 344 MiB. Não é o warmup (`--no-warmup` não muda).

### Qwen4 35B A3B: contexto de 256k (2026-12-07)

Era 64k (ub 2048); subi para 256k a pedido (projeto grande enchia os 64k). O modelo é híbrido:
só 11 das 41 camadas guardam KV, o resto é recorrente (estado fixo). Estimativa do
`llama-fit-params -fitp on` (contexto | buffer de compute), KV q8_0:

| ctx | KV | compute ub 2048 | compute ub 512 |
|---|---|---|---|
| 64k | 0,9 GB | 2,6 GB | — |
| 128k | 1,8 GB | 3,2 GB | 0,5 GB |
| 256k | 3,5 GB | 4,4 GB | 0,6 GB |
| 512k | 6,9 GB | 4,2 GB | 1,2 GB |
| 1M | 13,7 GB (q4_0: 7,3) | 4,0 + 7,8 na RAM | 2,5 GB |

**1M não cabe** nem com tudo fechado (q4_0 + ub 512 = 9,8 GB na GPU). O ub 512 é o que
viabiliza 256k. Medido (desktop ~0,9 GB, prompt 11k, sem cache): ub 512/fit-target 1024 → 81 t/s pp,
14,9 tg, mas margem só 753 MiB → fit-target 1280 → 72 t/s pp, 13,8 tg, margem ~1300 MiB.
(Antes, ub 2048 com apps abertos: pp 33-38 t/s. A comparação não isola o ub.)
O `--fit` decide quanto peso fica na GPU **na hora da carga**: abra os apps pesados antes
de carregar o modelo, ou `llm unload` depois de abrir. Releitura de 256k cheios sem cache: ~1 h.

### Inkling 2 Mini: o problema do op offload (modelo removido em 2026-12-08; a lição do `--no-op-offload` vale pra outros MoE)

Com a config padrão, o Inkling rodou a **4,6 t/s**, mais lento que só na CPU (7-8 t/s).
O log mostrava `Vulkan0 compute buffer size = 7348 MiB`: o *op offload* (copiar pesos
da CPU pra GPU a cada lote) reserva ~7,2-7,5 GB **fixos** nessa arquitetura,
qualquer que seja o contexto (8k-64k) ou o `-ub` (128-2048). Com isso o `--fit`
não tinha onde pôr pesos e jogava tudo pra CPU.

| config (32k) | margem | pp (11k) | tg |
|---|---|---|---|
| padrão (op offload ligado), ub 2048 | — | 84 t/s | 4,6 t/s |
| padrão, ub 512 | 669 MiB | 73 t/s | 6,6 t/s |
| **`--no-op-offload`, ub 512** | 1114 MiB | 56 t/s | **12,7 t/s** |
| `--no-op-offload`, ub 2048 | 1008 MiB | 53 t/s | 12,3 t/s |
| `--no-op-offload` + drafter DSpark (n-max 4) | **489 MiB** | 29 t/s | 7,8 t/s (aceitação 37%) |
| `--no-op-offload`, **64k** (escolhido) | 1127 MiB | 53 t/s | 12,2 t/s |

O drafter DSpark que vem no pull do Ollama não compensa aqui.

### Gemma 4 E4B (Q5_K_M, baixado do HF)

O `gemma4:latest` do Ollama não carrega no llama.cpp (visão+áudio no mesmo GGUF), então
foi trocado pelo Q5_K_M da Unsloth (escolhido por qualidade) + drafter MTP oficial.
2,3 GB do modelo são embeddings por camada (PLE) que o llama.cpp deixa na RAM.

| config | margem | pp (16k) | tg |
|---|---|---|---|
| 32k, KV q8_0 | 2761 MiB | 1559 t/s | 58,2 t/s |
| 128k, KV q8_0 | 1852 MiB | 1657 t/s | 58,3 t/s |
| 128k, KV f16 | 888 MiB | 1651 t/s | 59,1 t/s |
| 128k, f16 + MTP n=2 | 656 MiB (apertado) | 1660 t/s | 118,2 t/s (71% aceitos) |
| 128k, f16 + MTP n=3 | 656 MiB | 1656 t/s | 125,3 t/s (62%) |
| **96k, f16 + MTP n=2 (escolhido)** | **1228 MiB** | 1659 t/s | **118,2 t/s** |

llama-bench pp4096: ub512 1999 · ub1024 2057 · ub2048 2004 t/s (empate).

**Trocado pelo Q8_0 (mais qualidade)** — o Q5_K_M acima foi apagado. 4,9 GB vão pra GPU:

| config Q8_0 (MTP n=2) | margem | pp (16k) | tg |
|---|---|---|---|
| 48k, KV q8_0, ub 512 | 745 MiB | 1916 t/s | 88,5 t/s |
| **48k, KV q8_0, ub 256 (escolhido)** | **923 MiB** | 1827 t/s | **88,3 t/s** |
| 64k, KV q8_0, ub 256 | 776 MiB | 1846 t/s | 88,6 t/s |

### Benchmarks (`llama-bench`)

**Ornith 1.5 9B** — tudo na GPU, pp4096 / tg128 (t/s):

| -ub | FA off | FA on |
|---|---|---|
| 512 | 924 / 46,6 | **931 / 46,6** |
| 1024 | 915 / 46,2 | 927 / 45,3 |
| 2048 | 887 / 46,2 | 913 / 46,4 |

KV cache f16 vs q8_0 (FA on, ub 512), com contexto já preenchido:

| profundidade | f16 pp512 / tg128 | q8_0 pp512 / tg128 |
|---|---|---|
| 0 | 938 / 45,2 | 940 / 46,5 |
| 16k | 638 / 41,5 | 707 / 43,0 |
| 32k | 543 / **22,5** | 582 / **40,0** |

Contexto x VRAM (pico real; teto 7676 = 500 MiB de margem):
f16 32k 7003 · f16 48k 7531 · f16 64k 7992 ✗ · q8_0 64k 7092 · q8_0 80k 7349 · q8_0 96k 7668 (limite) · q8_0 128k 8167 ✗

**Bonsai 2 9B (removido em 2026-12-08)** — pp4096 / tg128: ub512 FA off 1160/78,2 · **FA on 1188/78,3** · ub1024 1132/1163 · ub2048 1072/1126 (tg ~78 em todos).
Contexto q8_0: 128k → margem 2539 · 224k → 816 · 256k → 231 ✗

**GLM-4 9B (removido)** — pp4096 / tg128: ub512 FA off 837/48,2 · **FA on 981/48,9** · ub1024 845/992 · ub2048 FA off **126** (estoura) / FA on 985.
Contexto q8_0: 64k → 897 · 80k → 541 (limite) · 96k → 185 ✗

**Gemma 4 26B A4B** — `-fitt 512` (fit refeito por combinação), pp4096 / tg128:

| -ub | FA off | FA on |
|---|---|---|
| 512 | 220 / 27,2 | 227 / 26,1 |
| 1024 | 322 / 26,2 | 312 / 26,7 |
| 2048 | 465 / 26,4 | **509 / 26,9** |

No server (64k, q8_0, ub 2048), geração de 600 tokens de código:
sem MTP 23,8 t/s (margem 707) · **MTP n-max 2 + fit-target 1024: 35,8 t/s, aceitação 90%** (margem 672) ·
MTP com fit-target 512: margem 263 ✗ · ub 4096: pp 684 mas margem 439 ✗

**Flint** — `-fitt 512`, pp4096 / tg128: ub512 151/33,6 · 158/34,2 — ub1024 247/33,6 · 259/34,4 — ub2048 323/33,6 · **387/34,3** (FA off / FA on).
Server 64k: pp 401, tg 31,6 (margem 509 com fit-target 512 → subi pra 768).

**Qwen3.8 27B** — `-fitt 512`, pp2048 / tg64: ub512 109/3,74 · ub1024 142/3,74 · **ub2048 154/3,69** (FA não muda nada).
Server 32k: sem MTP pp 149 / tg 3,3 · **com MTP pp 139 / tg 7,5** (aceitação 82-90%).

**Qwen3.6 27B** — `-fitt 512`, pp2048 / tg64: ub512 126/4,1 · ub1024 156/4,2 · **ub2048 173/4,1** (FA não muda nada).
Server 32k: sem MTP pp 170 / tg 3,6 · **com MTP pp 160 / tg 7,2** (aceitação 90-100%).

## Teste final via Pi (2026-12-01)

`pi -p ... --model llama-cpp/<id> --thinking <nível>`; tokens/s somando todas as requisições do loop do agente (log do router).
- **math**: menor n com n! terminando em exatamente 100 zeros (resposta 405) — thinking high (27B: medium)
- **go**: criar `Primes(n)` + testes de tabela e rodar `go test` — conferido por mim depois (`go test ./...`)
- **web**: versão estável atual do kernel em kernel.org (7.3.7 em 2026-12-01) — via `web_search` do pi-web-access

| modelo | math | go | web | tg no agente | pp no agente |
|---|---|---|---|---|---|
| ornith-1.5-9b | ✅ 37 s | ✅ 28 s | ✅ 15 s | 43-44 t/s | 530-840 t/s |
| bonsai-2-9b (removido) | ✅ 18 s | ✅ 32 s (12 tools, se corrigiu) | ✅ 10 s | 69-71 t/s | 560-1080 t/s |
| glm4-9b (removido) | ❌ 321 | ❌ não chamou ferramenta e **inventou** que passou | ❌ inventou "5.15.12" | 47 t/s | — |
| gemma4-26b-a4b Q4_K_M Ollama (substituído) | ✅ 139 s (3,9k tok de raciocínio) | ✅ 78 s | ✅ 34 s | 29-34 t/s (MTP 71-89%) | 215-335 t/s |
| **gemma4-26b-a4b QAT** | ✅ 105 s (3,0k tok) | ✅ 94 s | ✅ 45 s | 28-34 t/s (MTP 69-85%) | 170-284 t/s |
| flint-40b | ✅ 66 s | ✅ 77 s | ✅ 66 s | 30 t/s | 150-265 t/s |
| qwen3.8-27b | ✅ 123 s | ✅ 174 s | ✅ 153 s | 6,3-7,2 t/s (MTP 77-82%) | 94-134 t/s |
| qwen3.6-27b | ✅ 208 s | ✅ 204 s | ✅ 139 s | 6,3-7,1 t/s (MTP 84-93%) | 90-149 t/s |
| inkling-2-mini (removido) | ✅ 183 s (conferiu com bash) | ✅ 253 s | ✅ 150 s | 11,9 t/s | 45-53 t/s |
| gemma4-e4b Q5_K_M (substituído) | ✅ 15 s | ✅ 21 s (achou e corrigiu um erro de compilação) | ✅ 7 s | 110-121 t/s (MTP 70-83%) | 1590-1750 t/s |
| **gemma4-e4b Q8_0** | ✅ 24 s | ✅ 17 s (de primeira) | ✅ 9 s | 91-95 t/s (MTP 74-82%) | 1860-1970 t/s |

**GLM-4 9B não serve como agente** (por isso foi removido em 2026-12-01, inclusive do Ollama — `ollama pull glm4:9b` traz de volta): ele emite tool calls no formato próprio (`bash\ngo test ./...`), que o
llama.cpp não converte em chamada de ferramenta — o Pi nunca executa nada e o modelo alucina o resultado.
Serve só pra chat simples. No Pi ele aparece como "SEM ferramentas".

## Thinking / matemática

- Ornith, Bonsai, Qwen3.6: template Qwen (`enable_thinking`, ligado por padrão). No Pi: `thinkingFormat: qwen-chat-template`.
- Qwen3.8: `enable_thinking` + `reasoning_effort` (low/medium/xhigh). Pi mapeia high→xhigh.
- Gemma 4: thinking vem DESLIGADO no template; o preset liga (`chat-template-kwargs`), e o Pi manda por requisição.
- Flint: não tem interruptor — sempre raciocina.
- Orçamento: o Pi manda `thinking_budget_tokens` conforme o nível (minimal 1024 / low 2048 / medium 8192 / high 16384) e
  o llama-server encerra o raciocínio nesse limite. Para matemática difícil use `--thinking high` (ou `/thinking` no Pi).
- Sampling = model card de cada um (está no `models.ini`). Ornith tem um perfil "precise coding"
  (temp 0.6, presence 0) que não é o padrão aqui.

## Visão (opcional, não ativado)

Os projetores estão em `models/extras/`. Para ativar num modelo, acrescente na seção dele
`mmproj = /home/viniciusddrft/Meus projetos/llm/models/extras/<arquivo>` — custa ~0,6-1,2 GB de VRAM, então
reduza o `ctx-size` (ou suba o `fit-target`) e remeça. MTP e mmproj não funcionam juntos nos Qwen.
