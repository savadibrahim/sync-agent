"use strict";

const state = {
  agent: null,
  mappings: [],
  doctypes: [],
  tables: [],
  fields: {},   // doctype -> [{fieldname,label,fieldtype}]
  columns: {},  // table -> [{name,type,nullable}]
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
  if (!doctype || state.fields[doctype]) return;
  const payload = await api(`/api/erpnext/fields?doctype=${encodeURIComponent(doctype)}`);
  state.fields[doctype] = payload.fields || [];
}

async function loadColumns(table) {
  if (!table || state.columns[table]) return;
  const payload = await api(`/api/db/columns?table=${encodeURIComponent(table)}`);
  state.columns[table] = payload.columns || [];
}

function docFieldNames(doctype) {
  return (state.fields[doctype] || []).map((f) => f.fieldname);
}

function columnNames(table) {
  return (state.columns[table] || []).map((c) => c.name);
}

function renderMappings() {
  const host = $("mappingList");
  if (state.mappings.length === 0) {
    host.innerHTML = `<p class="muted">No mappings yet. Load the schema, then add one.</p>`;
    return;
  }
  host.innerHTML = state.mappings.map(renderMapping).join("");
}

function renderMapping(mapping, index) {
  const fields = docFieldNames(mapping.doctype);
  const columns = columnNames(mapping.table);
  const rows = (mapping.fields || []).map((row, fieldIndex) => `
    <div class="field-row">
      <select data-mi="${index}" data-fi="${fieldIndex}" data-act="docfield">
        ${optionList(fields, row.docfield, "-- docfield --")}
      </select>
      <select data-mi="${index}" data-fi="${fieldIndex}" data-act="column">
        ${optionList(columns, row.column, "-- column --")}
      </select>
      <button class="danger" data-mi="${index}" data-fi="${fieldIndex}" data-act="removeField">Remove</button>
    </div>`).join("");

  return `
  <div class="mapping">
    <div class="mapping-head">
      <h3>${escapeHtml(mapping.name || "Untitled mapping")}</h3>
      <div class="actions" style="margin:0">
        <label style="flex-direction:row;align-items:center;gap:6px">
          <input type="checkbox" data-mi="${index}" data-act="enabled" ${mapping.enabled ? "checked" : ""}>
          Enabled
        </label>
        <button class="danger" data-mi="${index}" data-act="removeMapping">Delete</button>
      </div>
    </div>
    <div class="grid">
      <label>Mapping name
        <input type="text" value="${escapeAttr(mapping.name)}" data-mi="${index}" data-act="name">
      </label>
      <label>DocType
        <select data-mi="${index}" data-act="doctype">
          ${optionList(state.doctypes, mapping.doctype, "-- doctype --")}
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
    </div>
    <div class="field-rows">${rows}</div>
    <div class="actions">
      <button class="secondary" data-mi="${index}" data-act="addField">Add field</button>
      <button class="secondary" data-mi="${index}" data-act="autoMap">Auto map matching names</button>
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
        status("schemaStatus", "");
        break;
      case "table":
        mapping.table = target.value;
        status("schemaStatus", "Loading columns...");
        await loadColumns(mapping.table);
        status("schemaStatus", "");
        break;
      case "key_column":
        mapping.key_column = target.value;
        return;
      case "modified_column":
        mapping.modified_column = target.value;
        return;
      case "direction":
        mapping.direction = target.value;
        return;
      case "docfield":
        mapping.fields[Number(target.dataset.fi)].docfield = target.value;
        return;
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
  if (event.target.dataset.act !== "name") return;
  const mapping = state.mappings[Number(event.target.dataset.mi)];
  if (mapping) mapping.name = event.target.value.trim();
});

$("mappingList").addEventListener("click", (event) => {
  const act = event.target.dataset.act;
  if (!act) return;
  const index = Number(event.target.dataset.mi);
  const mapping = state.mappings[index];
  if (!mapping) return;

  switch (act) {
    case "removeMapping":
      state.mappings.splice(index, 1);
      break;
    case "addField":
      mapping.fields = mapping.fields || [];
      mapping.fields.push({ docfield: "", column: "" });
      break;
    case "removeField":
      mapping.fields.splice(Number(event.target.dataset.fi), 1);
      break;
    case "autoMap": {
      const columns = new Set(columnNames(mapping.table));
      const taken = new Set((mapping.fields || []).map((f) => f.docfield));
      mapping.fields = mapping.fields || [];
      for (const fieldname of docFieldNames(mapping.doctype)) {
        if (columns.has(fieldname) && !taken.has(fieldname)) {
          mapping.fields.push({ docfield: fieldname, column: fieldname });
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
    state.tables = tables.tables || [];
    await hydrateMappingSchema();
    renderMappings();
    status("schemaStatus",
      `Loaded ${state.doctypes.length} doctypes and ${state.tables.length} tables`, "ok");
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
    direction: "pull",
    enabled: true,
    fields: [],
  });
  renderMappings();
});

$("saveMappings").addEventListener("click", async () => {
  status("schemaStatus", "Saving...");
  try {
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

function renderReport(report) {
  const host = $("runReport");
  if (!report || !report.direction) {
    host.innerHTML = `<p class="muted">No run recorded yet.</p>`;
    return;
  }
  const rows = (report.results || []).map((r) => `
    <tr>
      <td>${escapeHtml(r.mapping)}</td>
      <td>${escapeHtml(r.doctype)}</td>
      <td>${escapeHtml(r.table)}</td>
      <td>${r.read}</td>
      <td>${r.written}</td>
      <td>${r.skipped}</td>
      <td>${escapeHtml(r.watermark || "")}</td>
      <td class="${r.error ? "error" : ""}">${escapeHtml(r.error || "ok")}</td>
    </tr>`).join("");

  host.innerHTML = `
    <p class="muted">Last ${escapeHtml(report.direction)} started ${escapeHtml(report.started_at)}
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
    renderReport(payload.last_run);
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
    renderReport(payload.last_run);
  } catch (err) {
    status("erpStatus", err.message, "err");
  }
})();
