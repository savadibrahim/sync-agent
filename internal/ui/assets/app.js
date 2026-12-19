"use strict";

const state = {
  agent: null,
  mappings: [],
  doctypes: [], // [{name, istable}]
  tables: [],
  fields: {},       // doctype -> [{fieldname,label,fieldtype}]
  childTables: {},  // doctype -> [{fieldname,label,options}]
  istable: {},      // doctype -> bool
  columns: {},      // table -> [{name,type,nullable}]
};

// ------------------------------------------------------------- utilities ---

const $ = (id) => document.getElementById(id);

async function api(path, options = {}) {
  const response = await fetch(path, {
    headers: { "Content-Type": "application/json" },
    ...options,
  });
  let payload = {};
  try {
    payload = await response.json();
  } catch (err) {
    throw new Error(`${response.status} ${response.statusText}`);
  }
  if (!response.ok || payload.ok === false) {
    throw new Error(payload.error || `${response.status} ${response.statusText}`);
  }
  return payload;
}

function status(id, message, kind) {
  const el = $(id);
  el.textContent = message;
  el.className = kind ? `status ${kind}` : "status";
}

function optionList(values, selected, placeholder) {
  const parts = [`<option value="">${placeholder}</option>`];
  const known = new Set();
  for (const value of values) {
    known.add(value);
    const mark = value === selected ? " selected" : "";
    parts.push(`<option value="${escapeAttr(value)}"${mark}>${escapeHtml(value)}</option>`);
  }
  if (selected && !known.has(selected)) {
    parts.push(`<option value="${escapeAttr(selected)}" selected>${escapeHtml(selected)}</option>`);
  }
  return parts.join("");
}

function escapeHtml(value) {
  return String(value ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

const escapeAttr = escapeHtml;

// ------------------------------------------------------------------ tabs ---

document.querySelectorAll(".tab").forEach((tab) => {
  tab.addEventListener("click", () => {
    document.querySelectorAll(".tab").forEach((t) => t.classList.remove("active"));
    document.querySelectorAll(".panel").forEach((p) => p.classList.remove("active"));
    tab.classList.add("active");
    $(tab.dataset.panel).classList.add("active");
  });
});

// -------------------------------------------------------- settings forms ---

function applyAuthMode() {
  const mode = $("erpAuthMode").value;
  document.querySelectorAll(".oauth-field").forEach((el) =>
    el.classList.toggle("hidden", mode === "api_key"));
  document.querySelectorAll(".password-field").forEach((el) =>
    el.classList.toggle("hidden", mode !== "password"));
  document.querySelectorAll(".apikey-field").forEach((el) =>
    el.classList.toggle("hidden", mode !== "api_key"));
}

function applyEngine() {
  const engine = $("dbEngine").value;
  document.querySelectorAll(".sqlite-field").forEach((el) =>
    el.classList.toggle("hidden", engine !== "sqlite"));
  document.querySelectorAll(".server-field").forEach((el) =>
    el.classList.toggle("hidden", engine === "sqlite"));
}

function readERPNext() {
  return {
    base_url: $("erpUrl").value.trim(),
    auth_mode: $("erpAuthMode").value,
    client_id: $("erpClientId").value.trim(),
    client_secret: $("erpClientSecret").value,
    username: $("erpUsername").value.trim(),
    password: $("erpPassword").value,
    api_key: $("erpApiKey").value.trim(),
    api_secret: $("erpApiSecret").value,
  };
}

function readDatabase() {
  return {
    engine: $("dbEngine").value,
    file_path: $("dbFilePath").value.trim(),
    host: $("dbHost").value.trim(),
    port: Number($("dbPort").value || 0),
    name: $("dbName").value.trim(),
    user: $("dbUser").value.trim(),
    password: $("dbPassword").value,
    options: $("dbOptions").value.trim(),
  };
}

function fillForms(agent) {
  const erp = agent.erpnext || {};
  $("erpUrl").value = erp.base_url || "";
  $("erpAuthMode").value = erp.auth_mode || "client_credentials";
  $("erpClientId").value = erp.client_id || "";
  $("erpClientSecret").value = erp.client_secret || "";
  $("erpUsername").value = erp.username || "";
  $("erpPassword").value = erp.password || "";
  $("erpApiKey").value = erp.api_key || "";
  $("erpApiSecret").value = erp.api_secret || "";

  const database = agent.database || {};
  $("dbEngine").value = database.engine || "sqlite";
  $("dbFilePath").value = database.file_path || "";
  $("dbHost").value = database.host || "";
  $("dbPort").value = database.port || "";
  $("dbName").value = database.name || "";
  $("dbUser").value = database.user || "";
  $("dbPassword").value = database.password || "";
  $("dbOptions").value = database.options || "";

  applyAuthMode();
  applyEngine();
}

async function saveAgent(section) {
  const agent = {
    erpnext: readERPNext(),
    database: readDatabase(),
    ui_port: state.agent ? state.agent.ui_port : 0,
  };
  const payload = await api("/api/agent", { method: "POST", body: JSON.stringify(agent) });
  state.agent = payload.agent;
  status(section, "Saved", "ok");
}

$("erpAuthMode").addEventListener("change", applyAuthMode);
$("dbEngine").addEventListener("change", applyEngine);

$("erpTest").addEventListener("click", async () => {
  status("erpStatus", "Testing...");
  try {
    const payload = await api("/api/test/erpnext", {
      method: "POST",
      body: JSON.stringify(readERPNext()),
    });
    status("erpStatus", payload.message, "ok");
  } catch (err) {
    status("erpStatus", err.message, "err");
  }
});

$("erpSave").addEventListener("click", async () => {
  try {
    await saveAgent("erpStatus");
  } catch (err) {
    status("erpStatus", err.message, "err");
  }
});

$("dbTest").addEventListener("click", async () => {
  status("dbStatus", "Testing...");
  try {
    const payload = await api("/api/test/db", {
      method: "POST",
      body: JSON.stringify(readDatabase()),
    });
    status("dbStatus", payload.message, "ok");
  } catch (err) {
    status("dbStatus", err.message, "err");
  }
});

$("dbSave").addEventListener("click", async () => {
  try {
    await saveAgent("dbStatus");
  } catch (err) {
    status("dbStatus", err.message, "err");
  }
});

// -------------------------------------------------------------- mappings ---

async function loadFields(doctype) {
  if (!doctype) return;
  if (state.fields[doctype] && state.childTables[doctype]) return;
  const payload = await api(`/api/erpnext/fields?doctype=${encodeURIComponent(doctype)}`);
  state.fields[doctype] = payload.fields || [];
  state.childTables[doctype] = payload.child_tables || [];
  state.istable[doctype] = !!payload.istable;
  // Prefetch child DocType fields for flatten mapping.
  for (const child of state.childTables[doctype]) {
    if (child.options) {
      await loadFields(child.options).catch(() => {});
    }
  }
}

async function loadColumns(table) {
  if (!table || state.columns[table]) return;
  const payload = await api(`/api/db/columns?table=${encodeURIComponent(table)}`);
  state.columns[table] = payload.columns || [];
}

function doctypeNames() {
  return state.doctypes.map((d) => (typeof d === "string" ? d : d.name));
}

function doctypeLabel(name) {
  const entry = state.doctypes.find((d) => (typeof d === "string" ? d : d.name) === name);
  if (!entry) return name;
  if (typeof entry === "string") return entry;
  return entry.istable ? `${entry.name} (child)` : entry.name;
}

function optionListDoctypes(selected) {
  const parts = [`<option value="">-- doctype --</option>`];
  const known = new Set();
  for (const entry of state.doctypes) {
    const name = typeof entry === "string" ? entry : entry.name;
    known.add(name);
    const mark = name === selected ? " selected" : "";
    parts.push(`<option value="${escapeAttr(name)}"${mark}>${escapeHtml(doctypeLabel(name))}</option>`);
  }
  if (selected && !known.has(selected)) {
    parts.push(`<option value="${escapeAttr(selected)}" selected>${escapeHtml(selected)}</option>`);
  }
  return parts.join("");
}

function docFieldNames(doctype) {
  return (state.fields[doctype] || []).map((f) => f.fieldname);
}

function childTableOptions(doctype) {
  return state.childTables[doctype] || [];
}

function fieldSourceOptions(mapping) {
  // Sources: parent fields as "fieldname", child fields as "childtable.fieldname".
  const parts = [];
  for (const name of docFieldNames(mapping.doctype)) {
    parts.push({ value: name, label: name });
  }
  for (const child of childTableOptions(mapping.doctype)) {
    for (const name of docFieldNames(child.options)) {
      const value = `${child.fieldname}.${name}`;
      parts.push({ value, label: `${child.fieldname}.${name}` });
    }
  }
  return parts;
}

function encodeFieldSource(row) {
  return row.child_table ? `${row.child_table}.${row.docfield}` : (row.docfield || "");
}

function decodeFieldSource(value) {
  if (!value) return { child_table: "", docfield: "" };
  const dot = value.indexOf(".");
  if (dot > 0) {
    return { child_table: value.slice(0, dot), docfield: value.slice(dot + 1) };
  }
  return { child_table: "", docfield: value };
}

function columnNames(table) {
  return (state.columns[table] || []).map((c) => c.name);
}

function optionListSources(sources, selected, placeholder) {
  const parts = [`<option value="">${placeholder}</option>`];
  const known = new Set();
  for (const src of sources) {
    known.add(src.value);
    const mark = src.value === selected ? " selected" : "";
    parts.push(`<option value="${escapeAttr(src.value)}"${mark}>${escapeHtml(src.label)}</option>`);
  }
  if (selected && !known.has(selected)) {
    parts.push(`<option value="${escapeAttr(selected)}" selected>${escapeHtml(selected)}</option>`);
  }
  return parts.join("");
}

const expandedMappings = new Set();

function belongsToParent(parent, child) {
  if (!(child.is_child || state.istable[child.doctype]) || !child.parent_type) return false;
  return child.parent_type === parent.doctype || child.parent_type === parent.name;
}

function hostIndex(childIndex) {
  const child = state.mappings[childIndex];
  if (!child) return -1;
  for (let i = 0; i < state.mappings.length; i++) {
    if (i !== childIndex && belongsToParent(state.mappings[i], child)) return i;
  }
  return -1;
}

function renderMappings() {
  const host = $("mappingList");
  if (state.mappings.length === 0) {
    host.innerHTML = `<p class="muted">No mappings yet. Load the schema, then add one.
      Map a child DocType to its own table (or the same table), or flatten child fields
      onto a parent mapping via items.field → column.</p>`;
    return;
  }
  host.innerHTML = state.mappings
    .map((mapping, index) => (hostIndex(index) >= 0 ? "" : renderMapping(mapping, index)))
    .join("");
}

function renderMapping(mapping, index) {
  const columns = columnNames(mapping.table);
  const sources = fieldSourceOptions(mapping);
  const isChild = !!(mapping.is_child || state.istable[mapping.doctype]);
  const rows = (mapping.fields || []).map((row, fieldIndex) => `
    <div class="field-row">
      <select data-mi="${index}" data-fi="${fieldIndex}" data-act="source">
        ${optionListSources(sources, encodeFieldSource(row), "-- erpnext field --")}
      </select>
      <select data-mi="${index}" data-fi="${fieldIndex}" data-act="column">
        ${optionList(columns, row.column, "-- local column --")}
      </select>
      <input type="text" placeholder="default" value="${escapeAttr(row.default || "")}"
        data-mi="${index}" data-fi="${fieldIndex}" data-act="default">
      <button class="danger" data-mi="${index}" data-fi="${fieldIndex}" data-act="removeField">Remove</button>
    </div>`).join("");

  const childExtras = isChild ? `
      <label>Parent column (local)
        <select data-mi="${index}" data-act="parent_column">
          ${optionList(columns, mapping.parent_column, "-- column --")}
        </select>
      </label>
      <label>Parent DocType (for push)
        <input type="text" value="${escapeAttr(mapping.parent_type || "")}" data-mi="${index}" data-act="parent_type"
          placeholder="Sales Invoice">
      </label>
      <label>Parent fieldname (for push)
        <input type="text" value="${escapeAttr(mapping.parent_field || "")}" data-mi="${index}" data-act="parent_field"
          placeholder="items">
      </label>` : "";

  const open = expandedMappings.has(index);
  const nestedChildren = state.mappings
    .map((child, childIndex) => ({ child, childIndex }))
    .filter(({ childIndex }) => hostIndex(childIndex) === index);
  const childSection = nestedChildren.length === 0 ? "" : `
    <div class="child-tables">
      <h4>Child tables</h4>
      ${nestedChildren.map(({ child, childIndex }) => renderMapping(child, childIndex)).join("")}
    </div>`;
  const foldNote = isChild
    ? ` <span class="muted">${escapeHtml(mapping.parent_field || "child")}</span>`
    : "";
  return `
  <div class="mapping${open ? " open" : ""}">
    <div class="mapping-head">
      <button type="button" class="fold" data-mi="${index}" data-act="toggleMapping" aria-expanded="${open}">
        <span class="chevron" aria-hidden="true">${open ? "▾" : "▸"}</span>
        <span class="fold-title">${escapeHtml(mapping.name || "Untitled mapping")}</span>${foldNote}
      </button>
      <div class="actions" style="margin:0">
        <label style="flex-direction:row;align-items:center;gap:6px">
          <input type="checkbox" data-mi="${index}" data-act="enabled" ${mapping.enabled ? "checked" : ""}>
          Enabled
        </label>
        <button class="danger" data-mi="${index}" data-act="removeMapping">Delete</button>
      </div>
    </div>
    <div class="mapping-body${open ? "" : " hidden"}">
    <div class="grid">
      <label>Mapping name
        <input type="text" value="${escapeAttr(mapping.name)}" data-mi="${index}" data-act="name">
      </label>
      <label>DocType
        <select data-mi="${index}" data-act="doctype">
          ${optionListDoctypes(mapping.doctype)}
        </select>
      </label>
      <label>Local table
        <select data-mi="${index}" data-act="table">
          ${optionList(state.tables, mapping.table, "-- table --")}
        </select>
      </label>
      <label>Key column (holds ERPNext name)
        <select data-mi="${index}" data-act="key_column">
          ${optionList(columns, mapping.key_column, "-- column --")}
        </select>
      </label>
      <label>Local modified column (optional)
        <select data-mi="${index}" data-act="modified_column">
          ${optionList(columns, mapping.modified_column, "-- none --")}
        </select>
      </label>
      <label>Direction
        <select data-mi="${index}" data-act="direction">
          <option value="pull"${mapping.direction === "pull" ? " selected" : ""}>Pull only</option>
          <option value="push"${mapping.direction === "push" ? " selected" : ""}>Push only</option>
          <option value="both"${mapping.direction === "both" ? " selected" : ""}>Both</option>
        </select>
      </label>
      <label>Match column
        <select data-mi="${index}" data-act="local_filter_column">
          ${optionList(columns, mapping.local_filter_column, "-- none --")}
        </select>
      </label>
      <label>Match value
        <input type="text" value="${escapeAttr(mapping.local_filter_value || "")}" data-mi="${index}" data-act="local_filter_value"
          placeholder="Customer">
      </label>
      ${childExtras}
    </div>
    <div class="field-rows">${rows}</div>
    <div class="actions">
      <button class="secondary" data-mi="${index}" data-act="addField">Add field</button>
      <button class="secondary" data-mi="${index}" data-act="autoMap">Auto map matching names</button>
    </div>
    ${childSection}
    </div>
  </div>`;
}

$("mappingList").addEventListener("change", async (event) => {
  const target = event.target;
  const act = target.dataset.act;
  if (!act) return;
  const mapping = state.mappings[Number(target.dataset.mi)];
  if (!mapping) return;

  try {
    switch (act) {
      case "enabled":
        mapping.enabled = target.checked;
        return;
      case "name":
        mapping.name = target.value.trim();
        return;
      case "doctype":
        mapping.doctype = target.value;
        status("schemaStatus", "Loading fields...");
        await loadFields(mapping.doctype);
        mapping.is_child = !!state.istable[mapping.doctype];
        applyPartyRole(mapping);
        status("schemaStatus", "");
        break;
      case "table":
        mapping.table = target.value;
        status("schemaStatus", "Loading columns...");
        await loadColumns(mapping.table);
        applyPartyRole(mapping);
        status("schemaStatus", "");
        break;
      case "key_column":
        mapping.key_column = target.value;
        return;
      case "modified_column":
        mapping.modified_column = target.value;
        return;
      case "parent_column":
        mapping.parent_column = target.value;
        return;
      case "parent_type":
        mapping.parent_type = target.value.trim();
        return;
      case "parent_field":
        mapping.parent_field = target.value.trim();
        return;
      case "direction":
        mapping.direction = target.value;
        return;
      case "local_filter_column":
        mapping.local_filter_column = target.value;
        return;
      case "source": {
        const decoded = decodeFieldSource(target.value);
        const field = mapping.fields[Number(target.dataset.fi)];
        field.child_table = decoded.child_table;
        field.docfield = decoded.docfield;
        return;
      }
      case "column":
        mapping.fields[Number(target.dataset.fi)].column = target.value;
        return;
      default:
        return;
    }
    renderMappings();
  } catch (err) {
    status("schemaStatus", err.message, "err");
  }
});

$("mappingList").addEventListener("input", (event) => {
  const act = event.target.dataset.act;
  const mapping = state.mappings[Number(event.target.dataset.mi)];
  if (!mapping) return;
  if (act === "name") {
    mapping.name = event.target.value.trim();
    const title = event.target.closest(".mapping")?.querySelector(".fold-title");
    if (title) title.textContent = mapping.name || "Untitled mapping";
  }
  if (act === "parent_type") mapping.parent_type = event.target.value.trim();
  if (act === "parent_field") mapping.parent_field = event.target.value.trim();
  if (act === "default") {
    mapping.fields[Number(event.target.dataset.fi)].default = event.target.value;
  }
  if (act === "local_filter_value") mapping.local_filter_value = event.target.value.trim();
});

function applyPartyRole(mapping) {
  if (mapping.table && mapping.table !== "Party") return;
  if (mapping.local_filter_column && mapping.local_filter_value) return;
  if (mapping.doctype === "Customer") {
    mapping.local_filter_column = "role";
    mapping.local_filter_value = "Customer";
  }
  if (mapping.doctype === "Supplier") {
    mapping.local_filter_column = "role";
    mapping.local_filter_value = "Supplier";
  }
}

$("mappingList").addEventListener("click", (event) => {
  const target = event.target.closest("[data-act]");
  if (!target) return;
  const act = target.dataset.act;
  const index = Number(target.dataset.mi);
  const mapping = state.mappings[index];
  if (!mapping) return;

  switch (act) {
    case "toggleMapping": {
      if (expandedMappings.has(index)) expandedMappings.delete(index);
      else expandedMappings.add(index);
      break;
    }
    case "removeMapping": {
      state.mappings.splice(index, 1);
      const next = new Set();
      for (const openIndex of expandedMappings) {
        if (openIndex < index) next.add(openIndex);
        else if (openIndex > index) next.add(openIndex - 1);
      }
      expandedMappings.clear();
      for (const openIndex of next) expandedMappings.add(openIndex);
      break;
    }
    case "addField":
      mapping.fields = mapping.fields || [];
      mapping.fields.push({ child_table: "", docfield: "", column: "" });
      break;
    case "removeField":
      mapping.fields.splice(Number(target.dataset.fi), 1);
      break;
    case "autoMap": {
      const columns = new Set(columnNames(mapping.table));
      const taken = new Set((mapping.fields || []).map((f) => encodeFieldSource(f)));
      mapping.fields = mapping.fields || [];
      for (const fieldname of docFieldNames(mapping.doctype)) {
        if (columns.has(fieldname) && !taken.has(fieldname)) {
          mapping.fields.push({ child_table: "", docfield: fieldname, column: fieldname });
        }
      }
      break;
    }
    default:
      return;
  }
  renderMappings();
});

$("loadSchema").addEventListener("click", async () => {
  status("schemaStatus", "Loading schema...");
  try {
    const [doctypes, tables] = await Promise.all([
      api("/api/erpnext/doctypes"),
      api("/api/db/tables"),
    ]);
    state.doctypes = doctypes.doctypes || [];
    for (const entry of state.doctypes) {
      if (entry && entry.name) state.istable[entry.name] = !!entry.istable;
    }
    state.tables = tables.tables || [];
    fillMetaDoctypeSelect();
    await hydrateMappingSchema();
    renderMappings();
    const childCount = state.doctypes.filter((d) => d && d.istable).length;
    status("schemaStatus",
      `Loaded ${state.doctypes.length} doctypes (${childCount} child) and ${state.tables.length} tables`, "ok");
  } catch (err) {
    status("schemaStatus", err.message, "err");
  }
});

function fillMetaDoctypeSelect() {
  const sel = $("metaDoctype");
  if (!sel) return;
  sel.innerHTML = optionListDoctypes(sel.value || "");
}

$("mapFromMeta").addEventListener("click", async () => {
  const doctype = $("metaDoctype").value;
  if (!doctype) {
    status("schemaStatus", "Pick a DocType first (Load schema if the list is empty)", "err");
    return;
  }
  status("schemaStatus", `Mapping ${doctype} from metadata...`);
  try {
    const payload = await api("/api/meta/ensure", {
      method: "POST",
      body: JSON.stringify({
        doctype,
        table: $("metaTable").value.trim(),
        parent_type: $("metaParentType").value.trim(),
        parent_field: $("metaParentField").value.trim(),
        include_child_tables: $("metaIncludeChildren").checked,
        direction: "pull",
      }),
    });
    state.mappings = payload.mappings || [];
    expandedMappings.clear();
    await hydrateMappingSchema();
    renderMappings();
    status("schemaStatus", payload.message || "Done", "ok");
  } catch (err) {
    status("schemaStatus", err.message, "err");
  }
});

$("addMapping").addEventListener("click", () => {
  state.mappings.push({
    name: `mapping-${state.mappings.length + 1}`,
    doctype: "",
    table: "",
    key_column: "",
    modified_column: "",
    is_child: false,
    parent_column: "",
    parent_type: "",
    parent_field: "",
    direction: "pull",
    enabled: true,
    fields: [],
  });
  expandedMappings.add(state.mappings.length - 1);
  renderMappings();
});

$("saveMappings").addEventListener("click", async () => {
  status("schemaStatus", "Saving...");
  try {
    for (const mapping of state.mappings) {
      mapping.is_child = !!(mapping.is_child || state.istable[mapping.doctype]);
    }
    const payload = await api("/api/mappings", {
      method: "POST",
      body: JSON.stringify(state.mappings),
    });
    state.mappings = payload.mappings || [];
    renderMappings();
    status("schemaStatus", "Mappings saved", "ok");
  } catch (err) {
    status("schemaStatus", err.message, "err");
  }
});

// Load the fields and columns referenced by the saved mappings so their
// dropdowns show real options straight away.
async function hydrateMappingSchema() {
  const jobs = [];
  for (const mapping of state.mappings) {
    if (mapping.doctype) jobs.push(loadFields(mapping.doctype).catch(() => {}));
    if (mapping.table) jobs.push(loadColumns(mapping.table).catch(() => {}));
  }
  await Promise.all(jobs);
}

// ------------------------------------------------------------------- run ---

function renderRuns(runs, localRows) {
  const host = $("runReport");
  runs = runs || {};
  host.innerHTML = renderLocalRows(localRows) + renderReport(runs.pull, "Last pull") + renderReport(runs.push, "Last push");
}

function renderLocalRows(rows) {
  if (!rows || rows.length === 0) return "";
  const blocks = rows.map((row) => {
    const names = row.names || [];
    const shown = names.slice(0, 40);
    const listed = shown.map((name) => `<li>${escapeHtml(name)}</li>`).join("");
    const hidden = row.count - shown.length;
    const more = hidden > 0 ? `<li class="muted">and ${hidden} more</li>` : "";
    return `
      <h3>${escapeHtml(row.mapping)} <span class="muted">${row.count} in ${escapeHtml(row.table)}${row.match ? `, ${escapeHtml(row.match)}` : ""}</span></h3>
      <ul class="record-list">${listed}${more}</ul>`;
  }).join("");
  return `<h2 class="run-heading">On this computer</h2>${blocks}`;
}

function renderReport(report, title) {
  if (!report || !report.direction) {
    return `<h2 class="run-heading">${escapeHtml(title)}</h2><p class="muted">No ${escapeHtml(title.toLowerCase())} recorded yet.</p>`;
  }
  const rows = (report.results || []).map((r) => {
    const names = (r.records || []).slice(0, 20).map((name) => escapeHtml(name)).join(", ");
    const detail = names ? `<div class="muted">${names}${(r.records || []).length > 20 ? "…" : ""}</div>` : "";
    return `
    <tr>
      <td>${escapeHtml(r.mapping)}${detail}</td>
      <td>${escapeHtml(r.doctype)}</td>
      <td>${escapeHtml(r.table)}</td>
      <td>${r.read}</td>
      <td>${r.written}</td>
      <td>${r.skipped}</td>
      <td>${escapeHtml(r.watermark || "")}</td>
      <td class="${r.error ? "error" : ""}">${escapeHtml(r.error || "ok")}</td>
    </tr>`;
  }).join("");

  return `
    <h2 class="run-heading">${escapeHtml(title)}</h2>
    <p class="muted">Started ${escapeHtml(report.started_at)}
      and took ${escapeHtml(report.duration || "-")}${report.error ? ` - ${escapeHtml(report.error)}` : ""}</p>
    <div class="table-scroll">
      <table>
        <thead><tr>
          <th>Mapping</th><th>DocType</th><th>Table</th>
          <th>Read</th><th>Written</th><th>Skipped</th><th>Watermark</th><th>Result</th>
        </tr></thead>
        <tbody>${rows}</tbody>
      </table>
    </div>`;
}

async function runSync(direction) {
  const buttons = [$("runPull"), $("runPush")];
  buttons.forEach((b) => (b.disabled = true));
  status("runStatus", `Running ${direction}...`);
  try {
    const payload = await api(`/api/sync/${direction}`, { method: "POST" });
    renderRuns(payload.runs, payload.local_rows);
    status("runStatus", `${direction} finished`, "ok");
  } catch (err) {
    status("runStatus", err.message, "err");
  } finally {
    buttons.forEach((b) => (b.disabled = false));
  }
}

$("runPull").addEventListener("click", () => runSync("pull"));
$("runPush").addEventListener("click", () => runSync("push"));

// ----------------------------------------------------------------- start ---

(async function init() {
  try {
    const payload = await api("/api/state");
    state.agent = payload.agent;
    state.mappings = payload.mappings || [];
    fillForms(payload.agent);
    $("configDir").textContent = `Settings folder: ${payload.config_dir}`;
    renderMappings();
    renderRuns(payload.runs, payload.local_rows);
  } catch (err) {
    status("erpStatus", err.message, "err");
  }
})();
