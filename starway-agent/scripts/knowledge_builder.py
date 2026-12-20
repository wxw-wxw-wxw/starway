import os
from dotenv import load_dotenv
from langchain_community.embeddings import DashScopeEmbeddings
from langchain_community.vectorstores import Chroma
from text_chunker import chunk_markdown_file

load_dotenv()
def build_vector_database():
    chunks=chunk_markdown_file('data/七下/full_math_book.md')
    print('切分成功')
    model=DashScopeEmbeddings(model='text-embedding-v4')

    db_path='D:/computer/project2/db/chroma_math_db'
    print('开始写入')
    Chroma.from_documents(documents=chunks,embedding=model,persist_directory=db_path)
    print('写入成功')

if __name__=='__main__':
    build_vector_database()