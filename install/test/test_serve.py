"""Checks that serve.py serves files in dist and refuses anything outside it.

python3 install/test/test_serve.py
"""
import http.client
import os
import sys
import tempfile
import threading
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import serve  # noqa: E402


class ServeTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.dist = os.path.join(cls.tmp.name, "dist")
        os.mkdir(cls.dist)
        with open(os.path.join(cls.dist, "checksums.txt"), "w") as f:
            f.write("ok\n")
        with open(os.path.join(cls.tmp.name, "secret.txt"), "w") as f:
            f.write("outside\n")
        cls.srv = serve.server(cls.dist, "1.0.0", 0)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()
        cls.tmp.cleanup()

    def get(self, path):
        c = http.client.HTTPConnection("127.0.0.1", serve.port, timeout=5)
        c.request("GET", path)
        r = c.getresponse()
        r.read()
        c.close()
        return r.status

    def test_listens_on_localhost_only(self):
        self.assertEqual(self.srv.server_address[0], "127.0.0.1")

    def test_serves_a_file_in_dist(self):
        self.assertEqual(self.get("/download/v1.0.0/checksums.txt"), 200)

    def test_refuses_parent_folder(self):
        for p in ("/download/v1.0.0/../secret.txt", "/download/v1.0.0/..", "/download/v1.0.0/..%2fsecret.txt",
                  "/download/v1.0.0/..\\secret.txt"):
            self.assertEqual(self.get(p), 404, p)

    def test_refuses_absolute_path(self):
        outside = os.path.join(self.tmp.name, "secret.txt")
        for p in ("/download/v1.0.0/" + outside, "/download/v1.0.0//etc/passwd", "/download/v1.0.0/C:\\Windows\\win.ini"):
            self.assertEqual(self.get(p), 404, p)

    def test_resolve_keeps_inside(self):
        self.assertIsNotNone(serve.resolve(self.dist, "checksums.txt"))
        self.assertIsNone(serve.resolve(self.dist, "../secret.txt"))
        self.assertIsNone(serve.resolve(self.dist, os.path.join(self.tmp.name, "secret.txt")))


if __name__ == "__main__":
    unittest.main()
