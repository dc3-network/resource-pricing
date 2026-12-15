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

// Validates published data files against the published JSON Schema, independently of the Go code that wrote them.
//
//   node validate.mjs --dir <site directory>
//   node validate.mjs --url <site base URL>

import { readdir, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import Ajv2020 from 'ajv/dist/2020.js';
import addFormats from 'ajv-formats';

const SCHEMA_DIR = 'v1/schema/';
const INDEX_SCHEMA = 'dc3.pricing.v1.Index.schema.json';
const STATUS_SCHEMA = 'dc3.pricing.v1.Status.schema.json';
const CHANGES_SCHEMA = 'dc3.pricing.v1.ChangeSet.schema.json';
const READ_ATTEMPTS = 6;
const READ_RETRY_MS = 10000;

class DirSite {
  constructor(root) {
    this.root = root;
  }

  describe() {
    return 'directory ' + this.root;
  }

  async read(path) {
    return { text: await readFile(join(this.root, path), 'utf8'), headers: null };
  }

  async changeFiles() {
    try {
      const entries = await readdir(join(this.root, 'v1/changes'), { recursive: true });

      return entries.filter((e) => {
        return e.endsWith('.json');
      }).map((e) => {
        return 'v1/changes/' + e;
      }).sort();
    } catch (err) {
      if (err.code === 'ENOENT') {
        return [];
      }

      throw err;
    }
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
        return { text: await res.text(), headers: res.headers };
      }

      if (attempt >= READ_ATTEMPTS) {
        throw new Error('GET ' + this.base + path + ': HTTP ' + res.status);
      }

      await new Promise((resolve) => {
        setTimeout(resolve, READ_RETRY_MS);
      });
    }
  }

  // Change files are not listed in index.json, so URL mode validates only indexed files.
  async changeFiles() {
    return [];
  }
}

class Validator {
  constructor(site) {
    this.site = site;
    this.failures = 0;
    this.checked = 0;
    this.validators = new Map();
    this.ajv = new Ajv2020({ allErrors: true, strict: true, loadSchema: (uri) => {
      return this.loadSchema(uri);
    } });
    addFormats(this.ajv);
  }

  async loadSchema(uri) {
    const name = uri.split('/').pop();
    const { text } = await this.site.read(SCHEMA_DIR + name);

    return JSON.parse(text);
  }

  async validator(schemaName) {
    if (!this.validators.has(schemaName)) {
      this.validators.set(schemaName, await this.ajv.compileAsync(await this.loadSchema(schemaName)));
    }

    return this.validators.get(schemaName);
  }

  async check(path, schemaName) {
    const { text, headers } = await this.site.read(path);
    const validate = await this.validator(schemaName);

    this.checked++;

    if (validate(JSON.parse(text))) {
      console.log('ok      ' + path + ' (' + schemaName + ')');
    } else {
      this.failures++;
      console.log('INVALID ' + path + ' (' + schemaName + ')');
      console.log(this.ajv.errorsText(validate.errors, { separator: '\n        ' }));
    }

    return { text, headers };
  }

  async run() {
    console.log('validating ' + this.site.describe());

    const { text, headers } = await this.check('v1/index.json', INDEX_SCHEMA);
    const index = JSON.parse(text);

    if (headers !== null) {
      console.log('CORS    Access-Control-Allow-Origin: ' + (headers.get('access-control-allow-origin') ?? '(absent)'));
    }

    await this.check('v1/status.json', STATUS_SCHEMA);

    for (const file of index.files ?? []) {
      await this.check('v1/' + file.path, file.schema.replace(/^schema\//, ''));
    }

    for (const path of await this.site.changeFiles()) {
      await this.check(path, CHANGES_SCHEMA);
    }

    console.log(this.checked + ' files checked, ' + this.failures + ' invalid');

    return this.failures === 0;
  }
}

const main = async () => {
  const [flag, target] = process.argv.slice(2);

  if ((flag !== '--dir' && flag !== '--url') || !target) {
    console.error('usage: node validate.mjs --dir <site directory> | --url <site base URL>');
    process.exit(2);
  }

  const site = flag === '--dir' ? new DirSite(target) : new UrlSite(target);
  const ok = await new Validator(site).run();

  process.exit(ok ? 0 : 1);
};

main().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
