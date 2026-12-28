// The search page. The address bar holds the whole query, so every search can be
// shared, reloaded and reached with the back button. Results contain text from
// source files, so it is only ever inserted as text, never as HTML.

const $ = (id) => document.getElementById(id);
const form = $("form");
const queryBox = $("q");
const results = $("results");
const more = $("more");
const MORE = more.textContent;

const FIRST_FILES = 50;
const MOST_FILES = 1000; // the server's own limit

const number = new Intl.NumberFormat("en");
const plural = (n, one, many) => `${number.format(n)} ${n === 1 ? one : many}`;

/** Creates an element with a class and some children (nodes or strings). */
function element(tag, className, ...children) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  e.append(...children);
  return e;
}

// The query, as the parameters of both the page and /api/search.

function readForm() {
  const params = new URLSearchParams();
  if (queryBox.value) params.set("q", queryBox.value);
  if (form.elements.mode.value === "literal") params.set("literal", "1");
  if ($("ignore-case").checked) params.set("i", "1");
  if ($("repo").value) params.set("repo", $("repo").value);
  if ($("file").value) params.set("file", $("file").value);
  return params;
}

function fillForm(params) {
  queryBox.value = params.get("q") ?? "";
  form.elements.mode.value = params.get("literal") === "1" ? "literal" : "regex";
  $("ignore-case").checked = params.get("i") === "1";
  $("repo").value = params.get("repo") ?? "";
  $("file").value = params.get("file") ?? "";
}

// Searching

let running = null; // aborts the search in progress

/**
 * Shows whatever the address bar asks for. Given a number of files, it shows that
 * many of the same search, and until they are there keeps what it has.
 */
async function show(files) {
  // Aborting also makes sure that an old answer never replaces a newer one: the
  // code after each await runs only if its own search is still the current one.
  running?.abort();
  const search = (running = new AbortController());

  const params = new URLSearchParams(location.search);
  const query = params.get("q") ?? "";
  document.title = query ? `${query} - Trawl` : "Trawl code search";
  $("start").hidden = query !== "";
  if (!query) {
    clear();
    showIndexSize(search.signal);
    return;
  }

  results.setAttribute("aria-busy", "true");
  $("no-more").replaceChildren();
  const failed = files ? showNoMore : showError;
  // Most answers come at once; say something only if this one does not.
  const slow = setTimeout(() => (files ? more : $("summary")).replaceChildren("Searching…"), 300);
  search.signal.addEventListener("abort", () => clearTimeout(slow));
  try {
    if (files) params.set("files", files);
    else if (!params.has("files")) params.set("files", FIRST_FILES);
    const response = await fetch(`/api/search?${params}`, { signal: search.signal });
    const answer = await response.json();
    if (search.signal.aborted) return;
    if (!response.ok) {
      failed(answer.error.message);
      return;
    }
    if (files) history.replaceState(null, "", `?${params}`);
    showAnswer(answer);
  } catch {
    if (search.signal.aborted) return;
    failed("The server cannot be reached. Check your connection and search again.");
  } finally {
    clearTimeout(slow);
    if (!search.signal.aborted) results.removeAttribute("aria-busy");
  }
}

/** Goes to a new query, unless it is the one already shown. */
function go(params) {
  const url = params.size ? `?${params}` : location.pathname;
  if (params.toString() === new URLSearchParams(location.search).toString()) history.replaceState(null, "", url);
  else history.pushState(null, "", url);
  show();
}

// Showing what came back

function clear() {
  $("summary").replaceChildren();
  $("message").replaceChildren();
  results.replaceChildren();
  results.removeAttribute("aria-busy");
  $("no-more").replaceChildren();
  more.textContent = MORE;
  more.hidden = true;
}

function showError(message) {
  clear();
  $("message").append(element("p", "message error", message));
}

/** Says next to the button why there are no more files, and keeps the others. */
function showNoMore(message) {
  more.textContent = MORE;
  $("no-more").replaceChildren(element("p", "message error", `More files could not be loaded. ${message}`));
}

function showAnswer(answer) {
  clear();
  const { stats, files } = answer;
  const time = `${number.format(Math.max(1, Math.round(answer.elapsed_ms)))} ms`;

  if (answer.incomplete) {
    const reasons = (answer.problems ?? []).map((p) => `part ${p.shard + 1} of the index ${p.message}`).join("; ");
    $("message").append(element("p", "message",
      element("strong", "", "Some matches may be missing: "), `${reasons}.`));
  }

  if (stats.files_matched === 0) {
    const hints = [];
    if (form.elements.mode.value === "regex") hints.push("switch to plain text if you did not mean a regular expression");
    if (!$("ignore-case").checked) hints.push("ignore case");
    if ($("repo").value || $("file").value) hints.push("remove a filter");
    // That there are none is only known if everything was searched.
    const nothing = answer.incomplete
      ? [element("strong", "", "Nothing found"), " in the part that was searched"]
      : [element("strong", "", "No matches"), ` in ${plural(stats.files_total, "file", "files")}`];
    $("summary").append(...nothing, `, ${time}.`,
      hints.length ? ` You could ${hints.join(", or ")}.` : "");
    return;
  }

  $("summary").append(
    element("strong", "", plural(stats.lines_matched, "matching line", "matching lines")),
    ` in ${plural(stats.files_matched, "file", "files")}, ${time}. `,
    files.length < stats.files_matched ? `Showing the best ${number.format(files.length)} files. ` : "",
    `The index narrowed ${plural(stats.files_total, "file", "files")} down to ${number.format(stats.files_scanned)}.`);
  // An incomplete answer has files without lines for lack of time instead.
  if (!answer.incomplete && files.some((file) => file.lines.length === 0)) {
    $("message").append(element("p", "message", "The answer has reached its size limit, so use a narrower pattern or a file path."));
  }
  results.append(...files.map(fileElement));
  more.hidden = files.length >= stats.files_matched || files.length >= MOST_FILES;
}

function fileElement(file) {
  const rest = file.matching_lines - file.lines.length;
  const details = element("details", "",
    element("summary", "",
      element("span", "repo", file.repo),
      element("span", "path", file.path),
      element("span", "count", plural(file.matching_lines, "line", "lines"))));
  details.open = true;
  if (file.lines.length > 0) {
    const lines = element("div", "lines", element("ol", "", ...file.lines.map(lineElement)));
    lines.tabIndex = 0; // so that the keyboard can scroll long lines
    lines.setAttribute("role", "group");
    lines.setAttribute("aria-label", `Matching lines in ${file.path}`);
    details.append(lines);
  }
  if (rest > 0) details.append(element("p", "rest", `${plural(rest, "more matching line", "more matching lines")} not shown`));
  return details;
}

function lineElement(line) {
  const text = element("span", "text");
  const slice = byteSlicer(line.text);
  let end = 0;
  for (const range of line.ranges) {
    if (range.begin === range.end) continue; // matched without covering anything
    text.append(slice(end, range.begin), element("mark", "", slice(range.begin, range.end)));
    end = range.end;
  }
  text.append(slice(end));
  if (line.truncated) text.append("…");
  return element("li", "", element("span", "number", String(line.number)), text);
}

const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { ignoreBOM: true });

/** Like text.slice, but with offsets in bytes of UTF-8, as the server counts. */
function byteSlicer(text) {
  const bytes = encoder.encode(text);
  if (bytes.length === text.length) return (from, to) => text.slice(from, to);
  return (from, to) => decoder.decode(bytes.subarray(from, to));
}

async function showIndexSize(signal) {
  try {
    const response = await fetch("/api/info", { signal });
    if (!response.ok || signal.aborted) return;
    const info = await response.json();
    if (signal.aborted) return;
    const megabytes = Math.round(info.content_bytes / 1e6);
    $("size").replaceChildren(`${plural(info.files, "file", "files")}, ${number.format(megabytes)} MB of source.`);
  } catch {
    // Only decoration; a search will show the error if there is one.
  }
}

// Reacting to the user

form.addEventListener("submit", (event) => {
  event.preventDefault();
  go(readForm());
});

// A changed option applies at once if there is something to search for. Text
// fields wait for Enter: each half-typed pattern would be a search of its own,
// and short ones are the slowest.
for (const input of form.querySelectorAll('input[type="radio"], input[type="checkbox"]')) {
  input.addEventListener("change", () => {
    if (queryBox.value) go(readForm());
  });
}

more.addEventListener("click", () => {
  show(Math.min(results.childElementCount * 4, MOST_FILES));
});

window.addEventListener("popstate", () => {
  fillForm(new URLSearchParams(location.search));
  show();
});

/** Moves the focus by a number of files from the one that has it now. */
function moveFocus(by) {
  const files = [...results.querySelectorAll("summary")];
  const current = files.indexOf(document.activeElement.closest("details")?.querySelector("summary"));
  files[Math.max(current + by, 0)]?.focus();
}

document.addEventListener("keydown", (event) => {
  if (event.ctrlKey || event.metaKey || event.altKey) return;
  const typing = event.target.matches("input");
  if (event.key === "ArrowDown" && event.target === queryBox) moveFocus(+1);
  else if (event.key === "j" && !typing) moveFocus(+1);
  else if (event.key === "k" && !typing) moveFocus(-1);
  else if (event.key === "/" && !typing) {
    queryBox.focus();
    queryBox.select();
  } else return;
  event.preventDefault();
});

fillForm(new URLSearchParams(location.search));
if (!queryBox.value) queryBox.focus();
show();
