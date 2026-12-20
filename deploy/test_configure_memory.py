import tempfile
from pathlib import Path
import unittest

from configure_memory import add_key, read_embedding_key


class MemoryConfigurationTests(unittest.TestCase):
    def test_only_adds_embedding_preserving_original_bytes(self):
        original = 'DATABASE_URL=synthetic\r\nJWT_SECRET=keep\r\nAGENT_RUNTIME_RAG_ENABLED=false\r\n'
        self.assertEqual(add_key(original, 'synthetic-key'), original + 'DASHSCOPE_API_KEY=synthetic-key\r\n')

    def test_existing_same_key_is_noop_different_key_refused(self):
        original = 'DASHSCOPE_API_KEY=synthetic-key\n'
        self.assertEqual(add_key(original, 'synthetic-key'), original)
        with self.assertRaises(ValueError):
            add_key(original, 'different')

    def test_source_is_data_not_executable_and_only_one_key(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'synthetic.env'
            path.write_text('UNRELATED=do-not-import\nDASHSCOPE_API_KEY="synthetic-key"\n', encoding='utf-8')
            self.assertEqual(read_embedding_key(path), 'synthetic-key')
            path.write_text('DASHSCOPE_API_KEY=a\nDASHSCOPE_API_KEY=b\n', encoding='utf-8')
            with self.assertRaises(ValueError):
                read_embedding_key(path)


if __name__ == '__main__':
    unittest.main()
