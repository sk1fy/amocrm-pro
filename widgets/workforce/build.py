"""Build the two private Workforce widgets. No credentials are packaged."""
from pathlib import Path
from zipfile import ZipFile, ZIP_DEFLATED
import argparse
import json
import struct
import subprocess
import shutil
import re
from urllib.parse import urlsplit

src = Path(__file__).resolve().parent
targets = [
    ('schedule', 'rkrs_work_schedule', 'График работы', 'Смены, сотрудники и шаблоны графиков.'),
    ('distribution', 'rkrs_lead_distribution', 'Распределение сделок', 'Сотрудники, воронки и этапы amoCRM. Очередь и лимиты распределения.')
]
sizes = {'logo': (130,100), 'logo_main': (400,272), 'logo_medium': (240,84),
         'logo_min': (84,84), 'logo_small': (108,108)}


def read(name):
    return (src / name).read_text(encoding='utf-8')


def encode(data):
    return json.dumps(data, ensure_ascii=False, indent=2)


def build(kind, directory, title, desc, origin, output_dir):
    folder = output_dir / directory
    folder.mkdir(exist_ok=True, parents=True)
    logos = src / 'branding' / kind
    manifest = {
        'widget': {
            'name': 'widget.name',
            'description': 'widget.description',
            'short_description': 'widget.short_description',
            'version': '2.0.0',
            'interface_version': 2,
            'init_once': False, 'installation': True, 'locale': ['ru'],
            'support': {'email': 'amo@rkrs.ru'}
        },
        'locations': ['settings','advanced_settings'],
        'advanced': {'title': 'advanced.title'},
        'settings': {'connection': {'name': 'settings.connection', 'type': 'custom', 'required': False}}
    }
    translations = {
        'widget': {
            'name': f'Ракурс · {title}',
            'description': desc + f' После установки откройте «Настройки» → «{title}».',
            'short_description': desc
        },
        'settings': {'connection': 'Подключение к Ракурс'},
        'advanced': {'title': title}
    }

    # One AMD entry point. No extra loaders or dependencies in the package.
    script = '\n'.join([
        '/*! ' + read('license.txt') + '*/',
        'define([], function () {',
        '"use strict";',
        'const kind = ' + encode(kind) + ';',
        'const title = ' + encode(title) + ';',
        'const css = ' + encode(read('app.css') + read('cards.css') + read('controls.css')) + ';',
        'const coreOrigin = ' + encode(origin) + ';',
        read('core.js'),
        read('activation.js'),
        read('state.js'),
        read('application.js'),
        read('sdk.js'),
        '});\n'
    ])
    subprocess.run(['node', '--check'], input=script, text=True, check=True)
    files = {'script.js': script.encode(), 'manifest.json': encode(manifest).encode(),
             'i18n/ru.json': encode(translations).encode()}
    for logo, size in sizes.items():
        data = (logos / f'{logo}.png').read_bytes()
        assert struct.unpack('>II',data[16:24]) == size and len(data) < 300000
        files[f'images/{logo}.png'] = data
    output = folder / 'widget.zip'
    with ZipFile(output, 'w', compression=ZIP_DEFLATED, compresslevel=9) as archive:
        for name, content in files.items():
            archive.writestr(name, content)
    with ZipFile(output) as archive:
        assert archive.testzip() is None
        assert set(archive.namelist()) == set(files)
    shutil.copyfile(logos / 'logo_main.png',folder / 'integration.png')
    assert struct.unpack('>II',(folder / 'integration.png').read_bytes()[16:24]) == (400,272)
    print(f'{output} ({output.stat().st_size} bytes)')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--only', choices=['schedule','distribution'])
    parser.add_argument('--core-origin', required=True, help='Public HTTPS origin of Core')
    parser.add_argument('--output', type=Path, required=True, help='Output directory for integration folders')
    args = parser.parse_args()
    if not re.fullmatch(r'https://[a-zA-Z0-9.-]+(?::[0-9]{1,5})?/?', args.core_origin):
        parser.error('--core-origin requires an HTTPS origin without credentials, path, query or fragment')
    url = urlsplit(args.core_origin)
    if any(not part or part.startswith('-') or part.endswith('-') for part in url.hostname.split('.')):
        parser.error('Invalid Core host')
    try:
        if url.port == 0:
            parser.error('Invalid Core port')
    except ValueError:
        parser.error('Invalid Core port')
    origin = 'https://' + url.netloc
    choice = args.only
    for target in targets:
        if not choice or target[0] == choice:
            build(*target, origin, args.output)

    guide = read('README.md').split('## Сборка и локальные тесты')[0]
    (args.output / 'Установка.md').write_text(guide.replace('https://core.rkrs.ru', origin), encoding='utf-8')
