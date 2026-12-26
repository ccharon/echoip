"use strict";

// Runs the inline script of two rendered pages, one with a map and one without.
// The elements below stand in for the part of the DOM the script uses.
const assert = require("node:assert");
const fs = require("node:fs");
const vm = require("node:vm");

const [page, pageWithoutMap] = process.argv.slice(2).map((path) => fs.readFileSync(path, "utf8"));
const decode = (s) => s.replaceAll("&#34;", '"').replaceAll("&#39;", "'").replaceAll("&amp;", "&");
const attribute = (tag, name) => decode(tag.match(new RegExp(` ${name}="([^"]*)"`))?.[1] ?? "");
const mapSource = attribute(page, "data-src");

function element(dataset = {}) {
    const listeners = {};
    const attributes = {};
    return {
        dataset, attributes, value: "", textContent: "", replacement: null, focused: false,
        focus() { this.focused = true; },
        addEventListener: (type, fn) => { listeners[type] = fn; },
        fire: (type, event = {}) => listeners[type](event),
        setAttribute: (name, value) => { attributes[name] = value; },
        replaceWith(other) { this.replacement = other; },
    };
}

function load(html, search, clipboard) {
    const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];
    const elements = {};
    for (const [tag, id] of html.matchAll(/<[^>]* id="([^"]*)"[^>]*>/g)) {
        elements[id] = element({ src: attribute(tag, "data-src"), response: attribute(tag, "data-response") });
    }
    const chips = [element({ path: "", value: "" })];
    elements.endpoints.querySelectorAll = () => chips;
    const state = { elements, chips, opened: null, selected: null };
    const window = {
        location: { origin: "https://host.example:8443", search, assign: (url) => { state.opened = url; } },
        getSelection: () => ({ selectAllChildren: (node) => { state.selected = node; } }),
    };
    vm.runInNewContext(script, {
        window, URL, URLSearchParams, setTimeout: () => {},
        navigator: { clipboard },
        document: { getElementById: (id) => elements[id] ?? null, createElement: () => element() },
    });
    state.type = (value) => { elements.ip.value = value; elements.ip.fire("input"); };
    state.pick = (dataset) => {
        const chip = element(dataset);
        chips.push(chip);
        elements.endpoints.fire("click", { target: { closest: () => chip } });
    };
    return state;
}

async function main() {
    const other = /^Open the request/;
    let p = load(page, "?ip=2001:218::1");
    const { command, output, ip, map } = p.elements;

    assert.equal(ip.value, "2001:218::1");
    assert.equal(command.textContent, 'curl -L "https://host.example:8443/?ip=2001%3A218%3A%3A1"');
    assert.equal(output.textContent, "2001:218::1");

    p.type("2001:0218:0::1");
    assert.equal(output.textContent, "2001:218::1", "another spelling is the same address");
    p.type("8.8.8.8");
    assert.match(output.textContent, other);
    p.type("");
    assert.match(output.textContent, other, "an empty field asks for the visitor's address");
    assert.equal(command.textContent, 'curl -L "https://host.example:8443/"');

    p.type('a"b!$&c');
    assert.equal(command.textContent, 'curl -L "https://host.example:8443/?ip=a%22b%21%24%26c"');

    p.type("8.8.8.8");
    ip.fire("keydown", { key: "a" });
    assert.equal(p.opened, null);
    ip.fire("keydown", { key: "Enter" });
    assert.equal(p.opened, "/?ip=8.8.8.8");
    p.opened = null;
    p.elements.open.fire("click");
    assert.equal(p.opened, "/?ip=8.8.8.8");

    p.type("2001:218::1");
    p.pick({ path: "country", value: "Elbonia" });
    assert.equal(output.textContent, "Elbonia");
    assert.deepEqual(p.chips.map((chip) => chip.attributes["aria-pressed"]), ["false", "true"]);
    p.pick({ path: "city", value: "", unavailable: "not loaded" });
    assert.equal(output.textContent, "not loaded");
    p.pick({ path: "json" });
    assert.equal(JSON.parse(output.textContent).country, "Elbonia");
    assert.ok(!output.textContent.includes("user_agent"));

    assert.equal(map.replacement, null);
    p.elements["map-load"].fire("click");
    assert.equal(map.replacement.src, mapSource);
    assert.equal(map.replacement.referrerPolicy, "no-referrer");
    assert.ok(map.replacement.focused);

    await p.elements.copy.fire("click", { currentTarget: p.elements.copy });
    assert.equal(p.selected, command, "without a clipboard the command is selected");
    assert.equal(p.elements.copy.textContent, "Press Ctrl+C");

    let copied = null;
    p = load(page, "", { writeText: async (text) => { copied = text; } });
    assert.equal(p.elements.ip.value, "");
    assert.equal(p.elements.output.textContent, "2001:218::1");
    await p.elements.copy.fire("click", { currentTarget: p.elements.copy });
    assert.equal(copied, 'curl -L "https://host.example:8443/"');
    assert.equal(p.selected, null);

    p = load(pageWithoutMap, "");
    assert.equal(p.elements.command.textContent, 'curl -L "https://host.example:8443/"');
}

main().catch((error) => {
    console.error(error);
    process.exit(1);
});
