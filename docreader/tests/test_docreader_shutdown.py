import signal
import unittest
from unittest.mock import Mock, patch

from docreader.main import _wait_for_shutdown


class ShutdownTest(unittest.TestCase):
    def test_stop_is_outside_handler_with_grace(self):
        server = Mock()
        with patch("docreader.main.signal.signal") as install:
            def notify(timeout):
                self.assertGreater(timeout, 0)
                install.call_args.args[1](signal.SIGTERM, None)
                server.stop.assert_not_called()
                return True

            server.wait_for_termination.side_effect = notify
            _wait_for_shutdown(server)
            install.assert_called_with(signal.SIGTERM, install.return_value)
        server.stop.assert_called_once_with(grace=10)
        server.stop.return_value.wait.assert_called_once_with()
