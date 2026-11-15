"""Builds docs/database/erd.html from the migrations in backend/db.

The migrations are the single source of truth: this script parses them with the
real Postgres grammar (pglast / libpg_query), extracts tables, columns, keys,
cross-module references, indexes, checks and triggers, and embeds that model in
the ER diagram page.

    pip install pglast
    python docs/database/tools/build_erd.py
"""
import json
import pathlib
import re

import pglast
import pglast.stream
from pglast import ast, enums

HERE = pathlib.Path(__file__).resolve().parent
DOCS = HERE.parent
REPO = DOCS.parent.parent
SOURCES = [('core', REPO / 'backend' / 'db' / 'core' / 'migrations'),
           ('payments', REPO / 'backend' / 'db' / 'payments' / 'migrations')]
AUDIT_COLS = {'created_at', 'created_by', 'updated_at', 'updated_by', 'version'}
DERIVED = {'trips.user_cards', 'activity.feed_items', 'ledger.account_balances'}
MODULE_SCHEMAS = ('ref', 'platform', 'identity', 'profile', 'fleet', 'trips', 'dispatch', 'tracking',
                  'reviews', 'chat', 'activity', 'notify', 'ledger', 'payments')
TYPE_RE = re.compile(r'^\s*\w+\s+(timestamptz|text\[\]|text|uuid|bigint|integer|smallint|boolean|bytea|jsonb|inet|real|date|tstzrange|'
                     r'char\(\d+\)|numeric\(\d+, \d+\)|geography\(\w+, 4326\))', re.I)
TAGS = {'stamp_row': 'audited', 'capture_change': 'change-log', 'forbid_change': 'append-only',
        'log_status_change': 'status-history', 'sync_seats_available': 'seat-counter',
        'apply_entry': 'ledger', 'check_txn_balanced': 'ledger', 'create_balance_row': 'ledger'}


def table_key(db, schema, name):
    # The payments DB has its own copy of a few platform tables.
    return f'pay:{schema}.{name}' if db == 'payments' and schema == 'platform' else f'{schema}.{name}'


def short_type(t):
    return (t.replace('geography(Point, 4326)', 'geo point')
             .replace('geography(LineString, 4326)', 'geo line')
             .replace('numeric(3, 2)', 'numeric(3,2)'))


def build_model():
    tables, indexes, triggers, comments = {}, [], [], {}
    for db, path in SOURCES:
        src = '\n'.join(f.read_text(encoding='utf-8') for f in sorted(path.glob('*.sql')))

        def line_at(off):                       # pglast locations are character offsets
            start = src.rfind('\n', 0, off) + 1
            end = src.find('\n', off)
            return src[start:end if end >= 0 else None]

        for rs in pglast.parse_sql(src):
            s = rs.stmt
            if isinstance(s, ast.CreateStmt):
                if s.partbound is not None:      # partitions of a parent table
                    continue
                key = table_key(db, s.relation.schemaname, s.relation.relname)
                t = tables[key] = dict(key=key, db=db, schema=s.relation.schemaname, name=s.relation.relname,
                                       columns=[], fks=[], uniques=[], checks=[], pk=[], comment='',
                                       partitioned=s.partspec is not None, tags=[])
                for el in s.tableElts or ():
                    if isinstance(el, ast.ColumnDef):
                        line = line_at(el.location)
                        m = TYPE_RE.match(line)
                        note = line.split('--', 1)[1].strip() if '--' in line else ''
                        c = dict(name=el.colname, type=short_type(m.group(1)) if m else '?', nn=False, pk=False,
                                 uq=False, refs=[], comment=note)
                        for con in el.constraints or ():
                            ct = con.contype
                            if ct == enums.ConstrType.CONSTR_PRIMARY:
                                c['pk'] = c['nn'] = True
                                t['pk'] = [el.colname]
                            elif ct == enums.ConstrType.CONSTR_NOTNULL:
                                c['nn'] = True
                            elif ct == enums.ConstrType.CONSTR_UNIQUE:
                                c['uq'] = True
                            elif ct == enums.ConstrType.CONSTR_IDENTITY:
                                c['nn'] = True
                            elif ct == enums.ConstrType.CONSTR_FOREIGN:
                                t['fks'].append(dict(cols=[el.colname],
                                                     target=table_key(db, con.pktable.schemaname, con.pktable.relname),
                                                     tcols=[a.sval for a in con.pk_attrs] if con.pk_attrs else None))
                        ref = re.search(r'ref:\s*(.+)$', note)
                        if ref:
                            found = re.findall(r'\b(%s)\.(\w+)' % '|'.join(MODULE_SCHEMAS), ref.group(1))
                            c['refs'] = [f'{a}.{b}' for a, b in found]
                        t['columns'].append(c)
                    elif isinstance(el, ast.Constraint):
                        ct = el.contype
                        if ct == enums.ConstrType.CONSTR_PRIMARY:
                            t['pk'] = [k.sval for k in el.keys]
                            for c in t['columns']:
                                if c['name'] in t['pk']:
                                    c['pk'] = c['nn'] = True
                        elif ct == enums.ConstrType.CONSTR_UNIQUE:
                            cols = [k.sval for k in el.keys]
                            t['uniques'].append(dict(name=el.conname, cols=cols))
                            if len(cols) == 1:
                                for c in t['columns']:
                                    if c['name'] == cols[0]:
                                        c['uq'] = True
                        elif ct == enums.ConstrType.CONSTR_FOREIGN:
                            t['fks'].append(dict(name=el.conname, cols=[a.sval for a in el.fk_attrs],
                                                 target=table_key(db, el.pktable.schemaname, el.pktable.relname),
                                                 tcols=[a.sval for a in el.pk_attrs] if el.pk_attrs else None))
                        elif ct == enums.ConstrType.CONSTR_CHECK:
                            t['checks'].append(dict(name=el.conname, expr=pglast.stream.RawStream()(el.raw_expr)))
                        elif ct == enums.ConstrType.CONSTR_EXCLUSION:
                            t['checks'].append(dict(name=el.conname, expr='EXCLUDE USING gist: no two live rows may overlap in time'))
            elif isinstance(s, ast.CommentStmt) and s.objtype == enums.ObjectType.OBJECT_TABLE:
                schema, name = (n.sval for n in s.object)
                comments[table_key(db, schema, name)] = s.comment
            elif isinstance(s, ast.IndexStmt):
                full = src[rs.stmt_location: rs.stmt_location + rs.stmt_len].replace('\n', ' ')
                end = rs.stmt_location + rs.stmt_len
                tail = src[end: src.find('\n', end)]
                m = re.search(r'ON\s+\S+\s+(?:USING\s+(\w+)\s+)?\((.*?)\)(?:\s+WHERE\s+(.*))?$', full.strip(), re.S)
                indexes.append(dict(table=table_key(db, s.relation.schemaname, s.relation.relname), name=s.idxname,
                                    unique=bool(s.unique), method=(m.group(1) if m and m.group(1) else 'btree'),
                                    cols=m.group(2) if m else '', where=(m.group(3).strip() if m and m.group(3) else ''),
                                    comment=tail.split('--', 1)[1].strip() if '--' in tail else ''))
            elif isinstance(s, ast.CreateTrigStmt):
                triggers.append(dict(table=table_key(db, s.relation.schemaname, s.relation.relname),
                                     fn=s.funcname[-1].sval, args=[a.sval for a in s.args] if s.args else []))

    for key, t in tables.items():
        t['comment'] = comments.get(key, '')
        fk_cols = {c for fk in t['fks'] for c in fk['cols']}
        for c in t['columns']:
            c['isfk'] = c['name'] in fk_cols
            c['enc'] = c['name'].endswith('_enc')
            c['audit'] = c['name'] in AUDIT_COLS
        t['indexes'] = [i for i in indexes if i['table'] == key]
        tags = {TAGS.get(tr['fn'], tr['fn']) for tr in triggers if tr['table'] == key}
        if t['partitioned']:
            tags.add('partitioned')
        if key in DERIVED:
            tags.add('derived')
        t['tags'] = sorted(tags)
        hist = [tr['args'][0] for tr in triggers if tr['table'] == key and tr['fn'] == 'log_status_change']
        t['history_table'] = hist[0] if hist else None
        t['lrefs'] = [dict(col=c['name'], target=r) for c in t['columns'] if not c['audit'] for r in c['refs']]
    unknown = sorted({r['target'] for t in tables.values() for r in t['lrefs'] if r['target'] not in tables})
    if unknown:
        raise SystemExit(f'unknown -- ref: targets {unknown}')
    return dict(tables=list(tables.values()))


def main():
    model = build_model()
    payload = json.dumps(model, ensure_ascii=False, separators=(',', ':')).replace('</', '<\\/')
    page = (HERE / 'erd_template.html').read_text(encoding='utf-8').replace('__MODEL_JSON__', payload)
    (DOCS / 'erd.html').write_text(page, encoding='utf-8', newline='\n')
    t = model['tables']
    print(f"erd.html: {len(t)} tables, {sum(len(x['fks']) for x in t)} foreign keys, "
          f"{sum(len(x['lrefs']) for x in t)} cross-module refs, {sum(len(x['indexes']) for x in t)} indexes")


if __name__ == '__main__':
    main()
