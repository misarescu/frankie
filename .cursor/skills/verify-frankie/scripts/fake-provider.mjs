#!/usr/bin/env node
// A stand-in for a model provider's model list, so the providers page can be
// driven without spending money or sending a real key anywhere (D170):
//
//   node fake-provider.mjs <port> [key]      # key defaults to sk-fake-good
//
// Add a provider of kind OpenRouter with API base http://127.0.0.1:<port> to
// get OpenRouter's list shape (prices, context length, supported parameters),
// or of kind Anthropic to get Anthropic's (windows, effort capabilities). The
// ids are real ones because a save prices a model again from the catalogs
// (OpenRouter's public list, which needs the network here; the gateway's cost
// map is not running), and "acme/router" and "claude-brand-new" are ones no
// catalog prices, so a save refuses them. Any other key than the one given is
// answered 401, like a provider rejecting it.

import { createServer } from "node:http";

const port = Number(process.argv[2] || 18940);
const key = process.argv[3] || "sk-fake-good";

const openRouter = {
  data: [
    {
      id: "openai/gpt-5.1", name: "OpenAI: GPT-5.1", context_length: 400000,
      pricing: { prompt: "0.00000125", completion: "0.00001" }, supported_parameters: ["tools", "reasoning", "include_reasoning"],
    },
    {
      id: "anthropic/claude-haiku-4.5", name: "Anthropic: Claude Haiku 4.5", context_length: 200000,
      pricing: { prompt: "0.000001", completion: "0.000005" }, supported_parameters: ["tools", "reasoning"],
    },
    {
      id: "acme/router", name: "Acme: Auto Router", context_length: 200000,
      pricing: { prompt: "-1", completion: "-1" }, supported_parameters: [],
    },
  ],
};

const anthropic = {
  data: [
    {
      id: "claude-sonnet-4-5", display_name: "Claude Sonnet 4.5", max_input_tokens: 1000000,
      capabilities: { thinking: { supported: true } },
    },
    {
      id: "claude-haiku-4-5", display_name: "Claude Haiku 4.5", max_input_tokens: 200000,
      capabilities: { thinking: { supported: false } },
    },
    { id: "claude-brand-new", display_name: "Claude Brand New" },
  ],
  has_more: false,
};

createServer((req, res) => {
  const given = req.headers["x-api-key"] || String(req.headers.authorization || "").replace(/^Bearer /, "");
  const send = (code, body) => {
    res.writeHead(code, { "content-type": "application/json" });
    res.end(JSON.stringify(body));
  };
  if (given !== key) return send(401, { error: { message: "invalid API key" } });
  const path = new URL(req.url, "http://x").pathname;
  if (path === "/models") return send(200, openRouter);
  if (path === "/v1/models") return send(200, anthropic);
  send(404, { error: "not found" });
}).listen(port, "127.0.0.1", () => console.log(`fake provider on http://127.0.0.1:${port} (key ${key})`));
