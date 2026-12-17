// alpaca's catalogue: reads catalog.json, lists the models, and gives each
// one a page. Everything from the catalogue reaches the page as text, never
// as markup: it comes from repository metadata on Hugging Face.

const PAGE = 30;

const COMMANDS = [
  ["alpaca run qwen3-8b", "Install a model if it is missing, then chat with it in this folder."],
  ["alpaca run qwen3-8b \"why is the sky blue?\"", "Answer once and exit."],
  ["alpaca install hf.co/unsloth/Qwen3-8B-GGUF:Q8_0", "Any GGUF on Hugging Face, a URL, a file, or what Ollama already has."],
  ["alpaca models", "What is installed, and how big each one is."],
  ["alpaca show qwen3-8b", "Inside a model: its architecture, tensors, settings and the exact llama.cpp command it runs with."],
  ["alpaca config set ctx 32768 --model qwen3-8b", "Any llama.cpp setting, for one model or all of them. alpaca config lists every one."],
  ["alpaca chat --set temperature=0.2", "Override a setting for one session only."],
  ["alpaca serve", "Publish your models to your other machines, with a connect string to paste."],
  ["alpaca link <connect-string>", "On another machine: chat with the models on the one serving them."],
  ["alpaca remove qwen3-8b", "Uninstall a model."],
];

const state = {
  models: [],
  query: "",
  cap: "",
  sort: "popular",
  shown: PAGE,
  homeScroll: 0,
};

const $ = (sel, root = document) => root.querySelector(sel);

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === "class") node.className = v;
    else if (k === "text") node.textContent = v;
    else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v);
  }
  for (const c of children) if (c != null) node.append(c);
  return node;
}

// --- formatting ----------------------------------------------------------------

function bytes(n) {
  if (!n) return "";
  const units = ["B", "kB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) { n /= 1000; i++; }
  return (i === 0 ? n : n.toFixed(1)) + " " + units[i];
}

function count(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 1e7 ? 0 : 1) + "M";
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 1e4 ? 0 : 1) + "K";
  return String(n);
}

function context(n) {
  if (!n) return "";
  if (n >= 1048576 && n % 1048576 === 0) return (n / 1048576) + "M";
  if (n >= 1024 && n % 1024 === 0) return (n / 1024) + "K";
  return n.toLocaleString("en");
}

function ago(iso) {
  const days = Math.floor((Date.now() - new Date(iso)) / 864e5);
  if (!(days >= 0)) return "";
  if (days < 1) return "today";
  if (days < 30) return days + (days === 1 ? " day ago" : " days ago");
  const months = Math.floor(days / 30.4);
  if (months < 12) return months + (months === 1 ? " month ago" : " months ago");
  const years = Math.floor(months / 12);
  return years + (years === 1 ? " year ago" : " years ago");
}

// --- the copy control --------------------------------------------------------------

function commandWell(text) {
  const icon = $("#copy-icon").content.cloneNode(true);
  const button = el("button", { class: "copy", type: "button", "aria-label": "Copy " + text }, icon);
  button.addEventListener("click", async (e) => {
    e.stopPropagation();
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      const area = el("textarea", { class: "mono" });
      area.value = text;
      document.body.append(area);
      area.select();
      document.execCommand("copy");
      area.remove();
    }
    button.classList.add("done");
    clearTimeout(button._t);
    button._t = setTimeout(() => button.classList.remove("done"), 1400);
  });
  return el("div", { class: "cmd" },
    el("span", { class: "prompt", text: "$" }),
    el("span", { class: "text", text }),
    button);
}

function fillWells(root = document) {
  for (const node of root.querySelectorAll(".cmd[data-copy]")) {
    node.replaceWith(commandWell(node.dataset.copy));
  }
}

// --- the list ------------------------------------------------------------------------

function matches(m, words) {
  const hay = [m.name, m.title, m.family, m.architecture, m.author, (m.capabilities || []).join(" ")]
    .join(" ").toLowerCase();
  return words.every((w) => hay.includes(w));
}

function visible() {
  const words = state.query.toLowerCase().split(/\s+/).filter(Boolean);
  let list = state.models.filter((m) =>
    matches(m, words) && (!state.cap || (m.capabilities || []).includes(state.cap)));
  if (state.sort === "newest") {
    list = [...list].sort((a, b) => new Date(b.updated) - new Date(a.updated));
  }
  return list;
}

function row(m) {
  const caps = el("span", { class: "caps" });
  for (const c of m.capabilities || []) caps.append(el("span", { text: c }));
  const meta = el("div", { class: "meta" });
  for (const part of [
    m.params,
    m.context ? context(m.context) + " context" : "",
    bytes((m.quants || []).find((q) => q.tag === m.default)?.size),
    count(m.downloads) + " downloads",
    ago(m.updated),
  ]) if (part) meta.append(el("span", { text: part }));

  const main = el("a", { class: "row-main", href: "#/m/" + encodeURIComponent(m.name) },
    el("div", { class: "row-name" }, el("span", { class: "name", text: m.name }), caps),
    meta);
  return el("li", {}, el("div", { class: "row" }, main, commandWell("alpaca run " + m.name)));
}

function renderList() {
  const list = visible();
  const ol = $("#list");
  ol.replaceChildren(...list.slice(0, state.shown).map(row));
  $("#more").hidden = list.length <= state.shown;
  $("#empty").hidden = list.length > 0;
  $("#count").textContent = list.length === state.models.length
    ? state.models.length + " models"
    : list.length + " of " + state.models.length;
}

function renderCommands() {
  const dl = $("#cmds");
  dl.replaceChildren(...COMMANDS.map(([cmd, what]) =>
    el("div", {}, el("dt", {}, commandWell(cmd)), el("dd", { text: what }))));
}

// --- a model's page ---------------------------------------------------------------------

function fact(label, value) {
  if (!value) return null;
  return el("div", { class: "fact" }, el("dt", { text: label }), el("dd", { text: value }));
}

function hfLink(repo) {
  return el("a", { href: "https://huggingface.co/" + repo, rel: "noopener", text: repo });
}

function renderDetail(name) {
  const m = state.models.find((x) => x.name === name);
  const view = $("#detail");
  const back = el("a", { class: "back", href: "#/" });
  back.innerHTML = '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M10 3L5 8l5 5"/></svg>';
  back.append("All models");

  if (!m) {
    view.replaceChildren(back,
      el("div", { class: "d-head" }, el("h1", { text: name })),
      el("p", { class: "lede small", text: "This model is not in the catalogue. Anything on Hugging Face still installs by its repository:" }),
      el("div", { class: "d-run" }, commandWell("alpaca run hf.co/owner/repo")));
    return;
  }

  const sub = el("div", { class: "d-sub" });
  if (m.base) sub.append(el("span", {}, "from ", hfLink(m.base)));
  sub.append(el("span", {}, "weights by ", hfLink(m.repo)));

  const facts = el("dl", { class: "facts" });
  for (const f of [
    fact("Parameters", m.params),
    fact("Context", m.context ? context(m.context) + " tokens" : ""),
    fact("Architecture", m.architecture),
    fact("Can", (m.capabilities || []).join(", ")),
    fact("License", m.license),
    fact("Downloads", count(m.downloads)),
    fact("Updated", ago(m.updated)),
  ]) if (f) facts.append(f);

  const quants = el("div", { class: "quants" });
  for (const q of m.quants || []) {
    const isDefault = q.tag === m.default;
    const cmd = "alpaca run " + m.name + (isDefault ? "" : ":" + q.tag.toLowerCase());
    const tag = el("span", { class: "tag", text: q.tag });
    if (isDefault) tag.append(el("em", { text: "default" }));
    quants.append(el("div", { class: "quant" },
      tag,
      el("span", { class: "size", text: bytes(q.size) + (q.files > 1 ? " · " + q.files + " files" : "") }),
      commandWell(cmd)));
  }

  const sections = [
    back,
    el("div", { class: "d-head" }, el("h1", { text: m.name }), sub),
    el("div", { class: "d-run" }, commandWell("alpaca run " + m.name)),
    facts,
    el("section", { class: "d-section" },
      el("h2", { text: "Quantizations" }),
      el("p", { text: "Smaller files fit in less memory and run faster; larger ones keep more of the original model. The default is the usual balance." }),
      quants),
    el("section", { class: "d-section" },
      el("h2", { text: "Tune it" }),
      el("p", { text: "Every llama.cpp setting, for this model only. alpaca config lists them all; /settings changes them inside a chat." }),
      el("div", { class: "alts" },
        commandWell("alpaca config set ctx 32768 --model " + m.name),
        commandWell("alpaca show " + m.name))),
  ];
  if (m.alternatives?.length) {
    const alts = el("div", { class: "alts" });
    for (const a of m.alternatives) alts.append(commandWell("alpaca run hf.co/" + a.repo));
    sections.push(el("section", { class: "d-section" },
      el("h2", { text: "Other builds" }),
      el("p", { text: "The same model, quantized by someone else." }),
      alts));
  }
  view.replaceChildren(...sections);
}

// --- routing ----------------------------------------------------------------------------

function swap(show, hide) {
  if (!hide.hidden) {
    hide.hidden = true;
  }
  show.hidden = false;
  show.classList.remove("leaving");
  show.style.animation = "none";
  void show.offsetWidth; // restart the entrance
  show.style.animation = "";
}

function route() {
  const hash = decodeURIComponent(location.hash.slice(1));
  const home = $("#home");
  const detail = $("#detail");
  if (hash.startsWith("/m/")) {
    if (!detail.hidden && detail.dataset.name === hash.slice(3)) return;
    if (!home.hidden) state.homeScroll = scrollY;
    detail.dataset.name = hash.slice(3);
    renderDetail(hash.slice(3));
    swap(detail, home);
    scrollTo({ top: 0, behavior: "instant" });
    document.title = hash.slice(3) + " — alpaca";
    return;
  }
  if (home.hidden) {
    swap(home, detail);
    scrollTo({ top: state.homeScroll, behavior: "instant" });
  }
  document.title = "alpaca — models that run on your machine";
}

// --- wiring ------------------------------------------------------------------------------

function selectIn(group, button) {
  for (const b of group.querySelectorAll("button")) b.setAttribute("aria-selected", String(b === button));
}

function wire() {
  const q = $("#q");
  q.addEventListener("input", () => {
    state.query = q.value;
    state.shown = PAGE;
    renderList();
  });
  addEventListener("keydown", (e) => {
    if (e.key === "/" && document.activeElement !== q && !$("#home").hidden) {
      e.preventDefault();
      q.focus();
    }
    if (e.key === "Escape" && document.activeElement === q) {
      q.value = "";
      q.dispatchEvent(new Event("input"));
      q.blur();
    }
  });
  $("#caps").addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b) return;
    selectIn($("#caps"), b);
    state.cap = b.dataset.cap;
    state.shown = PAGE;
    renderList();
  });
  $("#sort").addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b) return;
    selectIn($("#sort"), b);
    state.sort = b.dataset.sort;
    renderList();
  });
  $("#more").addEventListener("click", () => {
    state.shown += PAGE;
    renderList();
  });
  for (const a of document.querySelectorAll("[data-scroll]")) {
    a.addEventListener("click", (e) => {
      e.preventDefault();
      const go = () => document.getElementById(a.dataset.scroll).scrollIntoView();
      if (location.hash.startsWith("#/m/")) {
        location.hash = "#/";
        requestAnimationFrame(() => requestAnimationFrame(go));
      } else go();
    });
  }
  addEventListener("hashchange", route);
}

async function main() {
  fillWells();
  renderCommands();
  wire();
  try {
    const res = await fetch("catalog.json", { cache: "no-cache" });
    const data = await res.json();
    state.models = data.models || [];
    if (data.generated) {
      $("#updated").textContent = "Catalogue gathered from Hugging Face " + ago(data.generated) + ".";
    }
  } catch {
    $("#count").textContent = "The catalogue did not load.";
  }
  renderList();
  route();
}

main();
