"""Exercise the dedicated Docker admission plugin without a Docker daemon."""
import concurrent.futures
import http.client
import json
import tempfile
import threading
import unittest
from email.message import Message
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest.mock import Mock, patch


class SandboxLimitTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix='octo-limit-test-')
        self.addCleanup(temp.cleanup)
        directory = temp.name
        source = Path(__file__).with_name('sandbox-limit.py').read_text(encoding='utf-8')
        source = source.replace("STATE='/var/lib/octo-sandbox-limit/reservations.json'",
                                'STATE=' + repr(str(Path(directory) / 'state.json')))
        source = source.replace("boot=open('/proc/sys/kernel/random/boot_id',encoding='utf8').read().strip()",
                                "boot='test-boot'")
        source = source.replace('os.fchmod(f.fileno(),0o600);', '')
        source = source.replace('socketserver.UnixStreamServer', 'socketserver.TCPServer')
        namespace = {'__name__': 'octo_limit_test'}
        exec(compile(source, 'sandbox-limit.py', 'exec'), namespace)
        self.plugin = namespace

    def test_parallel_admission_and_slot_reuse(self):
        namespace = self.plugin
        namespace['active_ids'] = lambda: []
        namespace['container_id'] = lambda ident: ident

        def request(index):
            return namespace['authorize']('/AuthZPlugin.AuthZReq', {
                'RequestMethod': 'POST',
                'RequestURI': '/v1.41/containers/container%d/start' % index,
            })

        with concurrent.futures.ThreadPoolExecutor(max_workers=10) as executor:
            results = list(executor.map(request, range(10)))
        winners = [i for i, result in enumerate(results) if result.get('Allow')]
        self.assertEqual(len(winners), 4)
        namespace['active_ids'] = lambda: ['container%d' % i for i in winners]
        for index in winners:
            namespace['authorize']('/AuthZPlugin.AuthZRes', {
                'RequestMethod': 'POST',
                'RequestURI': '/v1.41/containers/container%d/start' % index,
            })
        self.assertFalse(request(99).get('Allow'))
        namespace['active_ids'] = lambda: ['container%d' % i for i in winners[:-1]]
        self.assertTrue(request(100).get('Allow'))

    def test_reclaims_lost_response_without_double_counting_or_prefix_collision(self):
        plugin = self.plugin
        active = {'aabb', 'other'}
        plugin['active_ids'] = lambda: active
        plugin['container_id'] = lambda name: {'named': 'aabb', 'short': 'aabb'}.get(name, name)

        def request(name):
            return plugin['authorize']('/AuthZPlugin.AuthZReq', {
                'RequestMethod': 'POST',
                'RequestURI': '/containers/' + name + '/start',
            })['Allow']

        with patch.object(plugin['time'], 'monotonic', return_value=0) as now:
            self.assertTrue(request('named'))
            self.assertFalse(request('short'))
            self.assertTrue(request('aa'))
            self.assertTrue(request('another'))
            self.assertFalse(request('overflow'))
            active.add('another')
            now.return_value = plugin['PENDING_TTL']
            self.assertTrue(request('new'))
            self.assertFalse(request('overflow'))
            self.assertEqual(list(plugin['state']['pending']), ['new'])

    def test_http_admission_with_synthetic_docker(self):
        # Real HTTP requests to the plugin, no daemon or container operations.
        ids = {f'worker{i}': f'{i:064x}' for i in range(6)}
        running = set()

        def docker_get(path):
            if path == '/v1.52/containers/json':
                return [{'Id': ident} for ident in running]
            return {'Id': ids[path.split('/')[-2]]}

        self.plugin['docker_get'] = docker_get
        with ThreadingHTTPServer(('127.0.0.1', 0), self.plugin['Handler']) as httpd:
            worker = threading.Thread(target=httpd.serve_forever)
            worker.start()
            try:
                def request(index):
                    conn = http.client.HTTPConnection(*httpd.server_address, timeout=3)
                    try:
                        conn.request('POST', '/AuthZPlugin.AuthZReq', json.dumps({
                            'RequestMethod': 'POST',
                            'RequestURI': f'/containers/worker{index}/start',
                        }))
                        return json.loads(conn.getresponse().read())['Allow']
                    finally:
                        conn.close()

                self.assertTrue(request(0))
                running.add(ids['worker0'])
                for i in range(1, 4):
                    self.assertTrue(request(i))
                self.assertFalse(request(4))
                for entry in self.plugin['state']['pending'].values():
                    entry['at'] -= self.plugin['PENDING_TTL']
                self.assertTrue(request(5))
            finally:
                httpd.shutdown()
                worker.join()

    def test_bad_length_rejected_before_read(self):
        for lengths in (['-1'], ['4194305'], ['1', '2'], ['bad']):
            with self.subTest(lengths=lengths):
                handler = Mock()
                handler.headers = Message()
                for length in lengths:
                    handler.headers['Content-Length'] = length
                self.plugin['Handler'].do_POST(handler)
                handler.rfile.read.assert_not_called()
                self.assertIn(b'"Allow": false', handler.wfile.write.call_args.args[0])


if __name__ == '__main__':
    unittest.main()
