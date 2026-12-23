#!/usr/bin/env python3
"""Adiciona/atualiza o provider "llama-cpp" em ~/.pi/agent/models.json.
Não toca nos outros providers. Rode com o Pi FECHADO (ele reescreve o arquivo ao sair).
Backup anterior: ~/.pi/agent/models.json.bak-2026-12-01
"""
import json, os, sys

PATH = os.path.expanduser("~/.pi/agent/models.json")

# Qwen-family (Ornith, Bonsai, Qwen3.6): Pi manda chat_template_kwargs
# {enable_thinking, preserve_thinking} conforme o nível de thinking escolhido.
QWEN = {"thinkingFormat": "qwen-chat-template"}
# Gemma 4: o template só entende enable_thinking.
GEMMA = {"thinkingFormat": "chat-template",
         "chatTemplateKwargs": {"enable_thinking": {"$var": "thinking.enabled"}}}
# Inkling 2: o template só entende reasoning_effort (none/minimal/low/medium/high/xhigh/max;
# valor desconhecido dá erro no template). Desligado -> "none" via thinkingLevelMap.off.
INKLING = {"thinkingFormat": "chat-template",
           "chatTemplateKwargs": {"reasoning_effort": {"$var": "thinking.effort"}}}
# Qwen4: o template só aceita reasoning_effort = xhigh|high|low|off (outro valor dá erro;
# sem nada = high). O mapa do modelo esconde minimal/medium e libera o xhigh.
# O llama-server injeta enable_thinking=true por conta própria, e o template recusa
# enable_thinking=true + reasoning_effort=off (testado 2026-12-07) -> manda os dois,
# e no "off" vai só enable_thinking=false (= effort off).
QWEN4 = {"thinkingFormat": "chat-template",
         "chatTemplateKwargs": {"enable_thinking": {"$var": "thinking.enabled"},
                                "reasoning_effort": {"$var": "thinking.effort", "omitWhenOff": True}}}
# Flint: o template não tem interruptor de thinking (sempre raciocina).
FLINT = {"thinkingFormat": "chat-template", "chatTemplateKwargs": {}}

def m(id_, name, ctx, max_out, reasoning=True, compat=None, **extra):
    d = {"id": id_, "name": name, "reasoning": reasoning, "input": ["text"],
         "contextWindow": ctx, "maxTokens": max_out}
    if compat: d["compat"] = compat
    d.update(extra)
    return d

provider = {
    "name": "llama.cpp (local)",
    "baseUrl": "http://127.0.0.1:9931/v1",
    "api": "openai-completions",
    "apiKey": "none",
    "compat": {
        "supportsDeveloperRole": False,
        "supportsReasoningEffort": False,
        "supportsStore": False,
        "maxTokensField": "max_tokens",
        # o llama-server corta o raciocínio no orçamento do nível escolhido no Pi
        # (minimal 1024 / low 2048 / medium 8192 / high 16384 tokens)
        "thinkingTokenBudgetField": "thinking_budget_tokens",
    },
    "models": [
        m("ornith-1.5-9b",  "Ornith 1.5 9B (llama.cpp)",        81920,  32768, compat=QWEN),
        m("gemma4-26b-a4b", "Gemma 4 26B A4B QAT (llama.cpp)",  65536,  32768, compat=GEMMA),
        m("gemma4-e4b",     "Gemma 4 E4B Q8 (llama.cpp)",       49152,  16384, compat=GEMMA),
        m("flint-40b",      "Flint 40B (llama.cpp)",            65536,  32768, compat=FLINT),
        m("qwen4-35b-a3b",  "Qwen4 35B A3B (llama.cpp)",        262144, 32768, compat=QWEN4,
          thinkingLevelMap={"off": "off", "minimal": None, "low": "low", "medium": None,
                            "high": "high", "xhigh": "xhigh"},
          # sampling do model card: o preset usa o do thinking; sem thinking muda
          samplingParamsByThinkingLevel={"off": {"temperature": 0.7, "top_p": 0.8,
                                                 "presence_penalty": 1.5}}),
    ],
}

if __name__ == "__main__":
    ids = set(sys.argv[1:])  # ids reais do /v1/models, para conferir
    if ids:
        mine = {x["id"] for x in provider["models"]}
        if mine != ids:
            sys.exit(f"ids não batem com o router!\n  script: {sorted(mine)}\n  router: {sorted(ids)}")
    data = json.load(open(PATH))
    data.setdefault("providers", {})["llama-cpp"] = provider
    tmp = PATH + ".tmp"
    with open(tmp, "w") as f:
        json.dump(data, f, indent=2, ensure_ascii=False); f.write("\n")
    os.chmod(tmp, 0o600); os.replace(tmp, PATH)
    print("ok: providers =", list(data["providers"]))
