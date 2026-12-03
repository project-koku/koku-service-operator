#!/usr/bin/env python3
"""Exercise sync-client setup against the Keycloak Admin API contract."""

import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import subprocess
import threading
import unittest
from urllib.parse import parse_qs, urlsplit

SCRIPT = Path(__file__).with_name('deploy-rhbk.sh')
ROLES = ['view-users', 'query-users', 'view-realm']


class SyncSetupTest(unittest.TestCase):
    def run_setup(self, failure=None, repeat=False):
        state = {'assigned': [], 'scoped': [], 'scopes': set(), 'writes': []}

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def dispatch(self):
                path = urlsplit(self.path).path
                query = parse_qs(urlsplit(self.path).query)
                body = self.rfile.read(int(self.headers.get('Content-Length', 0)))
                code, response = 200, None
                if self.command == 'POST' and path.endswith('/token'):
                    response = {'access_token': 'fixture-admin'}
                elif self.command == 'GET' and path.endswith('/clients'):
                    cid = query['clientId'][0]
                    response = [{'id': 'rm' if cid == 'realm-management' else 'sync', 'clientId': cid}]
                elif self.command == 'GET' and path.endswith('/users'):
                    response = [{'id': 'sa'}]
                elif self.command == 'GET' and '/clients/rm/roles/' in path:
                    name = path.rsplit('/', 1)[1]
                    response = {'id': name, 'name': name}
                elif self.command == 'GET' and path.endswith('/client-scopes'):
                    response = [{'id': name, 'name': name} for name in ['roles', 'kc-admin-api'] if failure != 'missing-' + name]
                elif self.command == 'POST' and '/role-mappings/clients/rm' in path:
                    state['assigned'] = json.loads(body)
                    code = 204
                elif self.command == 'POST' and '/scope-mappings/clients/rm' in path:
                    state['scoped'] = json.loads(body)
                    code = 403 if failure == 'role-scope-write' else 204
                elif self.command == 'PUT' and '/default-client-scopes/' in path:
                    scope = path.rsplit('/', 1)[1]
                    state['scopes'].add(scope)
                    code = 403 if failure == 'client-scope-write' else 204
                else:
                    code, response = 404, {'error': 'Unexpected request: ' + path}
                if self.command != 'GET':
                    state['writes'].append((self.command, path))
                self.send_response(code)
                self.send_header('Content-Type', 'application/json')
                self.end_headers()
                if response is not None:
                    self.wfile.write(json.dumps(response).encode())

            do_GET = dispatch
            do_POST = dispatch
            do_PUT = dispatch

        server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        setup = '''
set -euo pipefail
source "$1"
LOG_LEVEL=ERROR
ensure_keycloak_admin_base() { :; }
fixture_url="$2"
keycloak_admin_base() { printf '%s' "$fixture_url"; }
get_admin_credentials() { ADMIN_USERNAME=fixture; ADMIN_PASSWORD=fixture; }
'''
        setup += 'assign_sync_client_realm_roles\n' * (2 if repeat else 1)
        try:
            result = subprocess.run(['bash', '-c', setup, 'sync-test', str(SCRIPT),
                                     f'http://127.0.0.1:{server.server_port}'],
                                    capture_output=True, text=True, timeout=20)
        finally:
            server.shutdown()
            server.server_close()
            thread.join()
        return result, state

    def test_read_roles_reach_scoped_admin_api_tokens(self):
        result, state = self.run_setup(repeat=True)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual({x['name'] for x in state['assigned']}, set(ROLES))
        self.assertEqual({x['name'] for x in state['scoped']}, set(ROLES))
        self.assertEqual(state['scopes'], {'roles', 'kc-admin-api'})
        self.assertFalse(any('realm-admin' in path for _, path in state['writes']))

    def test_scope_configuration_failure_is_fatal(self):
        for failure in ['missing-roles', 'missing-kc-admin-api', 'role-scope-write', 'client-scope-write']:
            with self.subTest(failure=failure):
                result, _ = self.run_setup(failure=failure)
                self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)


if __name__ == '__main__':
    unittest.main()
