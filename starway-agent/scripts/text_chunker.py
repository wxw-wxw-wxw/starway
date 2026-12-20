"""
=============================================================================
基于 LangChain 的语义级文本切分器 (Semantic Markdown Chunker)
职责: 摒弃暴力的按字数切分法，利用 Markdown AST (抽象语法树) 的特征，
      保证定理和公式的完整性，并为每一个文本块打上层级元数据 (Metadata)。
=============================================================================
"""
import os
from langchain_text_splitters import MarkdownHeaderTextSplitter

def chunk_markdown_file(md_file_path):
    """
    语义级拆块工厂 (Semantic Chunking Factory)
    
    设计亮点:
    通过识别 `#` 的数量，LangChain 会自动把这个标题下的所有正文连在一起切出来，
    并在 `metadata` 字典里记录：{"Chapter": "第十六章", "Section": "习题 16.2"}。
    当未来大模型利用这些 Chunk 回答问题时，它可以精确地告诉用户“参考自第十六章”。
    """
    if not os.path.exists(md_file_path):
        print(f"❌ 找不到文件: {md_file_path}")
        return

    # 1. 提取清理好的 Markdown 文本
    with open(md_file_path, 'r', encoding='utf-8') as f:
        markdown_document = f.read()

    print(f"📄 成功加载文本，总长度: {len(markdown_document)} 字符")

    # 2. 定义基于 AST 层级的切分映射规则
    headers_to_split_on = [
        ("#", "Chapter"),      # 映射一级标题
        ("##", "Section"),     # 映射二级标题
        ("###", "Subsection"), # 映射三级标题
    ]

    # 3. 初始化 LangChain 拆分器
    markdown_splitter = MarkdownHeaderTextSplitter(headers_to_split_on=headers_to_split_on)

    # 4. 执行切分，返回带 Metadata 的 Document 对象列表
    md_header_splits = markdown_splitter.split_text(markdown_document)

    print(f"🔪 切分完成！共生成 {len(md_header_splits)} 个语义块。\n")
    
    return md_header_splits