// resource-pricing: a public dataset of cloud and hardware list prices.
// Copyright (C) 2026 DC3 Network Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

'use strict';

// Validates published data files against the published JSON Schema, independently of the Go code that wrote them: every file
// index.json lists (cloud, hardware, fx and changes files) must match its schema and the size and SHA-256 the index gives, and in
// --dir mode every data file on disk must be listed in the index.
//
//   node validate.mjs --dir <site directory>
//   node validate.mjs --url <site base URL>

import { createHash } from 'node:crypto';
import { readdir, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import Ajv2020 from 'ajv/dist/2020.js';
import addFormats from 'ajv-formats';

const VERSION_DIR = 'v1/';
const SCHEMA_DIR = VERSION_DIR + 'schema/';
const INDEX_SCHEMA = 'dc3.pricing.v1.Index.schema.json';
const STATUS_SCHEMA = 'dc3.pricing.v1.Status.schema.json';
// Files under v1/ that are not data files and so are not listed in index.json.
const UNINDEXED = new Set(['index.json', 'status.json']);
const READ_ATTEMPTS = 6;
const READ_RETRY_MS = 10000;
// Pages serves files with Cache-Control: max-age=600, so for up to 10 minutes after a deployment an edge can serve a previous
// deployment's index.json or file. A site whose only problems are files differing from the index is validated again, a minute
// apart, until 11 minutes after the first run started.
const STALE_WINDOW_MS = 660000;
const STALE_RETRY_MS = 60000;

class DirSite {
  constructor(root) {
    this.root = root;
  }

  describe() {
    return 'directory ' + this.root;
  }

  async read(path) {
    return { body: await readFile(join(this.root, path)), headers: null };
  }

  // Every JSON file under v1/ outside the schema directory, relative to v1/.
  async dataFiles() {
    const entries = await readdir(join(this.root, VERSION_DIR), { recursive: true });

    return entries.map((e) => {
      return e.split('\\').join('/');
    }).filter((e) => {
      return e.endsWith('.json') && !e.startsWith('schema/') && !UNINDEXED.has(e);
    }).sort();
  }
}

class UrlSite {
  constructor(base) {
    this.base = base.endsWith('/') ? base : base + '/';
  }

  describe() {
    return 'site ' + this.base;
  }

  // Retries briefly: a fresh Pages deployment can take a moment to reach every edge.
  async read(path) {
    for (let attempt = 1; ; attempt++) {
      const res = await fetch(this.base + path, { headers: { Origin: 'https://example.com' } });

      if (res.ok) {
        return { body: Buffer.from(await res.arrayBuffer()), headers: res.headers };
      }

      if (attempt >= READ_ATTEMPTS) {
        throw new Error('GET ' + this.base + path + ': HTTP ' + res.status);
      }

      await new Promise((resolve) => {
        setTimeout(resolve, READ_RETRY_MS);
      });
    }
  }

  // A site cannot be listed over HTTP, so URL mode checks only the files the index lists.
  async dataFiles() {
    return null;
  }
}

class Validator {
  constructor(site) {
    this.site = site;
    this.failures = 0;
    this.stale = 0;
    this.checked = 0;
    this.validators = new Map();
    this.ajv = new Ajv2020({ allErrors: true, strict: true, loadSchema: (uri) => {
      return this.loadSchema(uri);
    } });
    addFormats(this.ajv);
  }

  async loadSchema(uri) {
    const name = uri.split('/').pop();
    const { body } = await this.site.read(SCHEMA_DIR + name);

    return JSON.parse(body.toString('utf8'));
  }

  async validator(schemaName) {
    if (!this.validators.has(schemaName)) {
      this.validators.set(schemaName, await this.ajv.compileAsync(await this.loadSchema(schemaName)));
    }

    return this.validators.get(schemaName);
  }

  fail(path, problem) {
    this.failures++;
    console.log('INVALID ' + path + ': ' + problem);
  }

  // Validates path against schemaName and, when entry (its index.json entry) is given, against the entry's bytes and sha256.
  async check(path, schemaName, entry) {
    const { body, headers } = await this.site.read(path);
    const validate = await this.validator(schemaName);
    const failuresBefore = this.failures;

    this.checked++;

    if (!validate(JSON.parse(body.toString('utf8')))) {
      this.fail(path, schemaName + '\n        ' + this.ajv.errorsText(validate.errors, { separator: '\n        ' }));
    }

    if (entry && body.length !== entry.bytes) {
      this.stale++;
      this.fail(path, body.length + ' bytes; index.json says ' + entry.bytes);
    }

    if (entry && createHash('sha256').update(body).digest('hex') !== entry.sha256) {
      this.stale++;
      this.fail(path, 'SHA-256 differs from index.json');
    }

    if (this.failures === failuresBefore) {
      console.log('ok      ' + path + ' (' + schemaName + ')');
    }

    return { body, headers };
  }

  async run() {
    console.log('validating ' + this.site.describe());

    const { body, headers } = await this.check(VERSION_DIR + 'index.json', INDEX_SCHEMA, null);
    const index = JSON.parse(body.toString('utf8'));
    const indexed = new Set();

    if (headers !== null) {
      console.log('CORS    Access-Control-Allow-Origin: ' + (headers.get('access-control-allow-origin') ?? '(absent)'));
    }

    await this.check(VERSION_DIR + 'status.json', STATUS_SCHEMA, null);

    for (const file of index.files ?? []) {
      indexed.add(file.path);
      await this.check(VERSION_DIR + file.path, file.schema.replace(/^schema\//, ''), file);
    }

    for (const path of (await this.site.dataFiles()) ?? []) {
      if (!indexed.has(path)) {
        this.fail(VERSION_DIR + path, 'not listed in index.json');
      }
    }

    console.log(this.checked + ' files checked, ' + this.failures + ' problems');

    return this.failures === 0;
  }

  // Only files differing from the index, which a stale edge explains.
  staleOnly() {
    return this.failures > 0 && this.failures === this.stale;
  }
}

const main = async () => {
  const [flag, target] = process.argv.slice(2);

  if ((flag !== '--dir' && flag !== '--url') || !target) {
    console.error('usage: node validate.mjs --dir <site directory> | --url <site base URL>');
    process.exit(2);
  }

  const site = flag === '--dir' ? new DirSite(target) : new UrlSite(target);

  const started = Date.now();

  for (;;) {
    const validator = new Validator(site);

    if (await validator.run()) {
      process.exit(0);
    }

    if (flag !== '--url' || !validator.staleOnly() || Date.now() - started + STALE_RETRY_MS > STALE_WINDOW_MS) {
      process.exit(1);
    }

    console.log('only files differing from index.json: validating again in ' + STALE_RETRY_MS / 1000 + ' s');

    await new Promise((resolve) => {
      setTimeout(resolve, STALE_RETRY_MS);
    });
  }
};

main().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
