import { requireThat } from './validation.mjs';

export async function* exportPages(getPage) {
  const seen = new Set();
  let cursor;
  for (let n = 0; ; n++) {
    requireThat(n < 100000, 'too_many_pages');
    const page = await getPage(cursor);
    requireThat(Array.isArray(page.items), 'invalid_page');
    yield page.items;
    cursor = page.next_cursor;
    if (cursor === undefined || cursor === '') return;
    requireThat(typeof cursor === 'string', 'invalid_cursor');
    requireThat(!seen.has(cursor), 'repeated_cursor');
    seen.add(cursor);
  }
}
