from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import math
import os
import sys
import urllib.error
import urllib.parse
import urllib.request


MODEL = 'qwen3-vl-embedding'
DIMENSIONS = 2560
MAX_REQUEST_BYTES = 1 << 20
MAX_RESPONSE_BYTES = 2 << 20  # Per upstream batch of up to ten vectors.


def configured_upstream():
    """Require an explicit HTTPS endpoint before starting the server."""
    value = os.environ.get('OCTO_EMBEDDING_UPSTREAM', '')
    try:
        if not value or value != value.strip() or any(ord(c) < 33 or ord(c) == 127 for c in value):
            raise ValueError
        parsed = urllib.parse.urlsplit(value)
        if (parsed.scheme.lower() != 'https' or not parsed.hostname or
                parsed.username is not None or parsed.password is not None or
                parsed.fragment or parsed.port == 0):
            raise ValueError
    except ValueError:
        raise ValueError('OCTO_EMBEDDING_UPSTREAM must be a valid HTTPS URL without credentials or a fragment') from None
    return value


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


# Redirects must not forward the client's credential to a different endpoint.
UPSTREAM_OPENER = urllib.request.build_opener(NoRedirect())


def request_texts(data):
    if not isinstance(data, dict):
        return None
    texts = data.get('input')
    if texts is None and isinstance(data.get('messages'), list):
        messages = data['messages']
        # The client may send either one conversation or a batch of independent
        # conversations. Preserve one output vector per conversation.
        conversations = messages if messages and isinstance(messages[0], list) else [messages]
        texts = []
        for conversation in conversations:
            if (not isinstance(conversation, list) or len(conversation) != 1 or
                    not isinstance(conversation[0], dict) or
                    conversation[0].get('role') != 'user' or
                    not isinstance(conversation[0].get('content'), list)):
                return None
            parts = conversation[0]['content']
            if not all(isinstance(p, dict) and p.get('type') == 'text' and
                       isinstance(p.get('text'), str) for p in parts):
                return None
            texts.append(''.join(p['text'] for p in parts))
    if isinstance(texts, str):
        texts = [texts]
    if (data.get('model') != MODEL or not isinstance(texts, list) or
            not texts or len(texts) > 64 or
            not all(isinstance(t, str) and t for t in texts)):
        return None
    return texts


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, status, data):
        body = json.dumps(data).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == '/health':
            self.reply(200, {'status': 'ok'})
        else:
            self.reply(404, {'error': 'not found'})

    def do_POST(self):
        if self.path != '/v1/embeddings':
            return self.reply(404, {'error': 'not found'})
        auth = self.headers.get('Authorization', '')
        if not auth.startswith('Bearer ') or not auth[7:].strip():
            return self.reply(401, {'error': 'Bearer credential required'})
        lengths = self.headers.get_all('Content-Length', [])
        if self.headers.get('Transfer-Encoding') or len(lengths) != 1:
            return self.reply(400, {'error': 'expected one Content-Length'})
        raw = lengths[0].strip()
        if not raw.isascii() or not raw.isdecimal():
            return self.reply(400, {'error': 'invalid Content-Length'})
        raw = raw.lstrip('0') or '0'
        if len(raw) > len(str(MAX_REQUEST_BYTES)) or int(raw) > MAX_REQUEST_BYTES:
            return self.reply(413, {'error': 'request too large'})
        length = int(raw)
        try:
            body = self.rfile.read(length)
            if len(body) != length:
                return self.reply(400, {'error': 'incomplete JSON request'})
            data = json.loads(body)
        except (ValueError, RecursionError):
            return self.reply(400, {'error': 'invalid JSON request'})
        texts = request_texts(data)
        if texts is None:
            return self.reply(400, {'error': 'only qwen3-vl-embedding text batches supported'})
        try:
            vectors = []
            usage = 0
            for start in range(0, len(texts), 10):
                batch = texts[start:start + 10]
                body = {'model': MODEL, 'input': {'contents': [{'text': t} for t in batch]},
                        'parameters': {'enable_fusion': False}}
                req = urllib.request.Request(
                    self.server.upstream, data=json.dumps(body).encode(),
                    headers={'Authorization': auth, 'Content-Type': 'application/json'})
                with UPSTREAM_OPENER.open(req, timeout=55) as response:
                    payload = response.read(MAX_RESPONSE_BYTES + 1)
                    if len(payload) > MAX_RESPONSE_BYTES:
                        raise ValueError('upstream response too large')
                    out = json.loads(payload)
                embeddings = out.get('output', {}).get('embeddings', [])
                if len(embeddings) != len(batch):
                    raise ValueError('embedding count mismatch')
                indices = []
                for i, embedding in enumerate(embeddings):
                    index = embedding.get('index', embedding.get('text_index', i))
                    vector = embedding.get('embedding', [])
                    if (type(index) is not int or not 0 <= index < len(batch) or
                            not isinstance(vector, list) or len(vector) != DIMENSIONS or
                            not all(type(x) in (int, float) and math.isfinite(x) for x in vector)):
                        raise ValueError('invalid vector')
                    indices.append(index)
                    vectors.append({'object': 'embedding', 'index': start + index, 'embedding': vector})
                if sorted(indices) != list(range(len(batch))):
                    raise ValueError('duplicate or missing index')
                tokens = out.get('usage', {}).get('total_tokens', 0)
                if type(tokens) is not int or tokens < 0:
                    raise ValueError('invalid token usage')
                usage += tokens
            self.reply(200, {'object': 'list', 'model': MODEL,
                             'data': sorted(vectors, key=lambda e: e['index']),
                             'usage': {'prompt_tokens': usage, 'total_tokens': usage}})
        except urllib.error.HTTPError as error:
            with error:
                status = 413 if error.code == 413 else 502
                self.reply(status, {'error': {'message': 'upstream embedding request failed',
                                              'upstream_status': error.code}})
        except Exception:
            self.reply(502, {'error': {'message': 'embedding conversion failed'}})


def main():
    try:
        upstream = configured_upstream()
    except ValueError as error:
        print(str(error), file=sys.stderr)
        return 1
    server = ThreadingHTTPServer(('0.0.0.0', 8090), Handler)
    server.upstream = upstream
    server.serve_forever()
    return 0


if __name__ == '__main__':
    sys.exit(main())
