#!/usr/bin/env bash
# llm — llama-server em modo ROUTER (multi-modelo sob demanda) + atalho pro harness.
#   llm                         menu
#   llm harness [modelo] [nível]  abre o harness já no modelo (liga o router se precisar)
#   llm start | stop            liga / desliga o router (porta 9931)
#   llm status                  router no ar? modelo carregado? VRAM
#   llm load <modelo>           carrega um modelo agora (senão carrega na 1ª mensagem)
#   llm unload                  tira o modelo da VRAM (router continua no ar)
#   llm logs                    acompanha o log
# Modelos e flags: ~/Meus projetos/llm/models.ini (a linha "; menu:" de cada seção aparece no menu)
set -uo pipefail
DIR="$HOME/Meus projetos/llm"; PORT=9931; URL="http://127.0.0.1:$PORT"; INI="$DIR/models.ini"
LOG="$DIR/logs/router.log"; PIDF="$DIR/logs/router.pid"
mkdir -p "$DIR/logs"
if [ -t 1 ]; then B=$'\e[1m' D=$'\e[2m' G=$'\e[32m' Y=$'\e[33m' R=$'\e[31m' N=$'\e[0m'
else B= D= G= Y= R= N=; fi

vram()    { echo "$(( $(cat /sys/class/drm/card1/device/mem_info_vram_used) / 1048576 ))/8176 MiB"; }
running() { [ -s "$PIDF" ] && kill -0 "$(cat "$PIDF")" 2>/dev/null; }
# "id status" de cada modelo que não está descarregado
loaded()  { running && curl -sf "$URL/models" | python -I -c 'import json,sys
for m in json.load(sys.stdin)["data"]:
    s=m["status"]["value"]
    if s!="unloaded": print(m["id"], s)'; }
# "id<TAB>descrição" na ordem do models.ini
models()  { awk '/^\[.*\]$/ { if (id!="" && id!="*") print id "\t" d; id=substr($0,2,length($0)-2); d=""; next }
                 /^; menu:/ { sub(/^; menu: */, ""); d=$0 }
                 END        { if (id!="" && id!="*") print id "\t" d }' "$INI"; }
known()   { models | cut -f1 | grep -qxF "$1"; }
ollama_busy() { ollama ps 2>/dev/null | tail -n +2 | grep -q .; }
pause()   { [ -t 0 ] && read -rsn1 -p "${D}(qualquer tecla volta)${N}"; }

start() {
  running && return 0
  if ollama_busy; then
    echo "${Y}O Ollama está com modelo na VRAM — os dois juntos estouram os 8 GB:${N}"; ollama ps
    [ -t 0 ] || { echo "Descarregue antes: ollama stop <modelo>"; return 1; }
    read -rp "Descarregar do Ollama agora? [s/N] " a
    [[ $a == [sS]* ]] || { echo "cancelado"; return 1; }
    ollama ps | awk 'NR>1 {print $1}' | xargs -r -n1 ollama stop
  fi
  # --models-preset : config por modelo (models.ini)
  # --models-max 1  : só 1 modelo por vez; trocar de modelo descarrega o anterior antes
  # --host 127.0.0.1: só acesso local
  # --cors-origins localhost: páginas abertas no navegador não podem usar o
  #                 servidor (sem isso, qualquer site poderia chamar a API local)
  setsid -f llama-server \
    --models-preset "$INI" \
    --models-max 1 \
    --host 127.0.0.1 --port "$PORT" \
    --cors-origins localhost \
    >"$LOG" 2>&1 < /dev/null
  sleep 1; pgrep -n -f "llama-server --models-preset $INI" > "$PIDF"
  for _ in $(seq 1 20); do curl -sf "$URL/health" >/dev/null && break; sleep 0.5; done
  running || { echo "${R}o router não subiu — veja $LOG${N}"; return 1; }
  echo "${G}router no ar${N} em $URL (pid $(cat "$PIDF"))"
}

stop() {
  running || { echo "router já está parado"; return 0; }
  kill "$(cat "$PIDF")"; for _ in $(seq 1 30); do running || break; sleep 0.5; done
  rm -f "$PIDF"; echo "router parado. VRAM: $(vram)"
}

status() {
  if running; then
    echo "${G}● router no ar${N} (pid $(cat "$PIDF")) em $URL"
    echo "  carregado: $(loaded | paste -sd, || true)"
  else echo "${D}○ router parado${N}"; fi
  echo "  VRAM: $(vram)"
  ollama_busy && echo "  ${Y}! o Ollama também está com modelo carregado${N}"
  return 0
}

load() {   # carrega e espera ficar pronto
  known "$1" || { echo "${R}modelo desconhecido: $1${N}"; return 1; }
  start || return 1
  curl -s -X POST "$URL/models/load" -H 'Content-Type: application/json' -d "{\"model\":\"$1\"}" >/dev/null
  printf 'carregando %s ' "$1"; local seen=0 st
  for _ in $(seq 1 600); do
    st=$(loaded | awk -v id="$1" '$1==id {print $2}')
    [ "$st" = loaded ] && { echo " ${G}pronto${N} · VRAM $(vram)"; return 0; }
    [ -n "$st" ] && seen=1
    [ -z "$st" ] && [ $seen = 1 ] && { echo " ${R}falhou — veja $LOG${N}"; return 1; }
    printf .; sleep 0.5
  done
  echo " ${R}demorou demais — veja $LOG${N}"; return 1
}

unload() {
  local any=0
  for m in $(loaded | awk '{print $1}'); do
    any=1; curl -sf -X POST "$URL/models/unload" -H 'Content-Type: application/json' -d "{\"model\":\"$m\"}" >/dev/null
    echo "descarregado: $m"
  done
  [ $any = 1 ] || echo "nenhum modelo carregado"
  echo "VRAM: $(vram)"
}

open_harness() {   # $1 modelo, $2 nível de thinking (opcional)
  known "$1" || { echo "${R}modelo desconhecido: $1${N}"; models | cut -f1 | sed 's/^/  /'; return 1; }
  start || return 1
  # pré-carrega enquanto o harness abre: a 1ª resposta sai mais rápido
  ( curl -s -X POST "$URL/models/load" -H 'Content-Type: application/json' -d "{\"model\":\"$1\"}" >/dev/null 2>&1 & )
  exec harness -m "$1" ${2:+-t "$2"}
}

# ---------- menu (escreve no stderr pra funcionar dentro de $(...)) ----------
pick_model() {
  local i=0 ids=() cur; cur=$(loaded | awk '{print $1}')
  echo >&2; echo "  ${B}Qual modelo?${N}" >&2
  while IFS=$'\t' read -r id desc; do
    i=$((i+1)); ids+=("$id")
    if [ "$id" = "$cur" ]; then mark="${G}●${N}"; else mark=" "; fi
    printf '  %s%d%s %s %-16s %s%s%s\n' "$B" "$i" "$N" "$mark" "$id" "$D" "$desc" "$N" >&2
  done < <(models)
  printf '  %sq%s   voltar\n> ' "$B" "$N" >&2
  local k; if [ "$i" -le 9 ]; then read -rsn1 k; else read -r k; fi; echo >&2
  [[ $k =~ ^[0-9]+$ ]] && [ "$k" -ge 1 ] && [ "$k" -le "$i" ] || return 1
  echo "${ids[k-1]}"
}

pick_thinking() {
  echo >&2; echo "  ${B}Raciocínio (thinking)?${N}" >&2
  echo "  ${B}Enter${N} padrão (low)   ${B}1${N} off   ${B}2${N} low   ${B}3${N} high   ${B}4${N} xhigh ${D}(matemática)${N}   ${B}q${N} voltar" >&2
  printf '> ' >&2; local k; read -rsn1 k; echo >&2
  case $k in "") echo "" ;; 1) echo off ;; 2) echo low ;; 3) echo high ;; 4) echo xhigh ;; *) return 1 ;; esac
}

menu() {
  local id lvl k
  while :; do
    clear
    echo "${B}llm${N} · llama.cpp"; status; echo
    echo "  ${B}1${N}  Abrir no harness"
    echo "  ${B}2${N}  Carregar modelo"
    echo "  ${B}3${N}  Descarregar modelo"
    echo "  ${B}4${N}  Ligar router"
    echo "  ${B}5${N}  Desligar router"
    echo "  ${B}6${N}  Ver log ${D}(Ctrl+C volta)${N}"
    echo "  ${B}q${N}  Sair"
    printf '> '; read -rsn1 k || { echo; exit 0; }; echo
    case $k in
      1) id=$(pick_model) || continue; lvl=$(pick_thinking) || continue; clear; open_harness "$id" "$lvl"; pause ;;
      2) id=$(pick_model) || continue; load "$id"; pause ;;
      3) unload; pause ;;
      4) start; pause ;;
      5) stop; pause ;;
      6) trap : INT; tail -n 30 -f "$LOG"; trap - INT ;;
      q|Q) exit 0 ;;
    esac
  done
}

case "${1:-}" in
  "")     if [ -t 0 ] && [ -t 1 ]; then menu; else status; fi ;;
  harness) id=${2:-}; [ -n "$id" ] || id=$(pick_model) || exit 1; open_harness "$id" "${3:-}" ;;
  start)  start ;;
  stop)   stop ;;
  status) status ;;
  load)   [ -n "${2:-}" ] || { echo "uso: llm load <modelo>"; models | cut -f1 | sed 's/^/  /'; exit 1; }; load "$2" ;;
  unload) unload ;;
  logs)   tail -f "$LOG" ;;
  *)      sed -n '2,9p' "$(readlink -f "$0")"; exit 1 ;;
esac
