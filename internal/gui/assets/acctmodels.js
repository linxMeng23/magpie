// An account's or key's own models, its open picker (#474): the chips of
// the models it may serve, ticked for those it serves, and Save, Select
// all available, All models and Cancel. app.js's accountModels draws the
// pill and loads this when a pill is opened; it weighs nothing on the core.
// A chip's right-click tests its model on this account (accttests.js).
//
// acctModelsBox fills box, the picker of p's account or key ref (isKey),
// named name, whose saved list is own.
window.acctModelsBox = function (box, p, ref, isKey, name, own) {
  const chips = el("div", "mchips");
  // Served models, and media models enabled in the provider editor. Media
  // models are kept apart from p.models because agents cannot chat with them.
  const state = acctModels;
  const needsList = isKey && state.keyListProvider !== p;
  if (needsList) {
    state.keyListProvider = p;
    state.keyListed = undefined;
  }
  const offered = acctOffered(p);
  const ids = [...offered];
  const added = new Set(p.accountAdded?.[String(ref).toLowerCase()] || []);
  // Undefined while reading, null when the last fetch didn't tell us.
  // The picker state survives a redraw, but not switching to another key.
  const waiting = () => isKey && state.keyListed === undefined;
  const known = () => isKey && state.keyListed instanceof Set;
  const listed = (id) => !known() || state.keyListed.has(id) || added.has(id);
  const available = () => offered.filter(listed);
  const keyHint = el("span", "hint");
  keyHint.setAttribute("role", "status");
  const foot = el("div", "acm-foot");
  const save = el("button", "text primary", t("Save"));
  const post = async (allow, msg) => {
    const was = acctModels;
    acctModels = null;
    if (!await accountAction("provider/accountmodels", { id: p.id, account: ref, allow, offered: allow.length ? acctOffered(p) : undefined }, msg)) { acctModels = was; renderProviders(); }
  };
  const draw = () => {
    for (const id of state.chosen) if (!ids.includes(id)) ids.push(id);
    chips.replaceChildren();
    const tells = modelTells(ids.map((id) => p.models.find((x) => x.id === id) || { id }));
    for (const id of ids) {
      const m = p.models.find((x) => x.id === id) || { id, name: p.drawNames?.[id] || p.filmNames?.[id] };
      const on = state.chosen.includes(id);
      const unlisted = !listed(id);
      const c = el("button", "mchip pick" + (on ? " on" : "") + (unlisted ? " noapi" : ""));
      c.disabled = waiting() || (unlisted && !on);
      c.setAttribute("aria-pressed", String(on));
      c.append(el("span", "", m?.name && m.name !== id ? m.name : id));
      const tell = tellTag(tells.get(id));
      if (tell) c.append(tell);
      if (unlisted) {
        c.title = t("Not in this key’s fetched model list");
        c.setAttribute("aria-description", c.title);
      } else if (m?.name && m.name !== id) c.title = id;
      c.onclick = () => {
        if (acctModels !== state || c.disabled) return;
        state.chosen = on ? state.chosen.filter((x) => x !== id) : [...state.chosen, id];
        draw();
      };
      // its right-click tests the model on this account, or on every
      // account (accttests.js; CNYellowMaster on X)
      window.acctChipDot?.(c, p, ref, id);
      if (!c.disabled) c.oncontextmenu = (e) => chipMenu(e, c, id);
      chips.append(c);
    }
    if (!ids.length) chips.append(el("span", "hint", t("Pick the provider's models first.")));
    save.disabled = waiting() || !state.chosen.length;
    av.disabled = all.disabled = waiting() || (known() && !available().length);
    all.title = t(known() ? "Select all models in this key’s fetched list" : "Every model of the provider, as an account without a list of its own");
    keyHint.hidden = !isKey || known();
    keyHint.textContent = isKey && !known() ? t(waiting() ? "Loading…" : "Model support for this key is unknown") : "";
  };
  const noTest = modelTestWhy(p);
  const chipMenu = (e, c, id) => {
    e.preventDefault();
    const again = agentMenu?.anchor === c || protoMenu?.anchor === c;
    closeAgentMenu();
    closeProtoMenu();
    if (again) return;
    const tests = (f) => () => modDraw("testEveryAccount", () => import("./accttests.js"), f, statusErr);
    openRowMenu(c, [{ name: "Test this model", icon: PLAY_ICON, off: !!noTest, why: noTest, tip: name, run: tests(() => testOnAccount(p, id, ref, name, draw)) },
      ...p.testPicks ? [{ name: "Test on every account", icon: PLAY_ICON, off: !!noTest, why: noTest, tip: t("One small request to each account, three at a time, to find the ones that don't answer"), run: tests(() => testEveryAccount(p, id, c, draw)) }] : []],
    { x: e.clientX, y: e.clientY });
  };
  save.onclick = () => {
    if (acctModels !== state || save.disabled) return;
    save.classList.add("busy");
    post(state.chosen, t("{who} serves only {models}", { who: name, models: state.chosen.join(", ") }));
  };
  const av = el("button", "text action", t("Select all available"));
  av.title = t(isKey ? "Ticks every model this key's own list has, un-ticked ones too" : "Ticks every model this account's own list has, else every model shown");
  av.onclick = async () => {
    if (acctModels !== state || av.disabled) return;
    let models = ids;
    if (isKey) {
      if (known()) models = available();
    } else {
      const r = await api("provider/keylisted", { id: p.id, account: ref }).catch((e) => (status(e.message, "warn"), null));
      if (acctModels !== state || r === null) return;
      if (r?.known) models = r.models.filter((x) => ids.includes(x));
    }
    for (const id of models) if (!state.chosen.includes(id)) state.chosen.push(id);
    chips.isConnected ? draw() : renderProviders();
  };
  const all = el("button", "text action", t("All models"));
  all.onclick = () => {
    if (acctModels !== state || all.disabled) return;
    if (known()) {
      state.chosen = available();
      draw();
    } else if (own.length) post([], t("{who} serves every model again", { who: name }));
    else { acctModels = null; renderProviders(); }
  };
  const x = el("button", "text", t("Cancel"));
  x.onclick = () => { acctModels = null; renderProviders(); };
  foot.append(el("span", "hint", t(isKey ? "Only the models picked go to this key; the others go to the provider's other keys." : "Only the models picked go to this account; the others go to the provider's other accounts.")), el("span", "grow"), av, all, x, save);
  box.append(keyHint, chips, foot, acctAddedFold(p, ref, isKey, name));
  draw();
  if (needsList) {
    void api("provider/keylisted", { id: p.id, account: ref }).catch(() => null).then((r) => {
      if (acctModels !== state || state.keyListProvider !== p) return;
      state.keyListed = r?.known === true && Array.isArray(r.models) ? new Set(r.models) : null;
      // A refreshed list may remove a model picked since the last Save.
      // It's no longer selectable; keep any previously saved override.
      if (known()) state.chosen = state.chosen.filter((id) => listed(id) || own.includes(id));
      chips.isConnected ? draw() : renderProviders();
    });
  }
};

// acctAddedFold: under Advanced, folded, the model ids the account or key
// was given beyond the provider's list (DD on Discord: Claude Mythos 5.2
// on one setup-token account, which no list names). Agents are offered
// them, and they go to this account or key alone.
function acctAddedFold(p, ref, isKey, name) {
  const had = p.accountAdded?.[String(ref).toLowerCase()] || [];
  const [fold, inner] = advFold({ cls: "acm-added", open: had.length > 0 || acctModels?.addedOpen, keep: (o) => { if (acctModels) acctModels.addedOpen = o; }, inner: "acm-added-in" });
  const i = input(had.join(", "), t(isKey ? "Model ids this key has beyond the list, comma separated" : "Model ids this account has beyond the list, comma separated"));
  i.setAttribute("aria-label", t("Added model ids"));
  const save = el("button", "text", t("Save"));
  const ids = () => [...new Set(i.value.split(/[\s,]+/).filter(Boolean))];
  const sync = () => { save.disabled = ids().join() === had.join(); };
  i.oninput = sync;
  save.onclick = () => {
    const models = ids();
    save.classList.add("busy");
    accountAction("provider/accountadded", { id: p.id, account: ref, allow: models },
      models.length ? t("{who} also serves {models}", { who: name, models: models.join(", ") }) : t("{who} serves no added models", { who: name }));
  };
  const was = i.onkeydown;
  i.onkeydown = (e) => { was?.(e); if (e.key === "Enter" && !save.disabled) save.onclick(); };
  sync();
  inner.append(i, save);
  return fold;
}
