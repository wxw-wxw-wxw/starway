"""
=============================================================================
高可用 PDF 图像解析器 (High-Availability PDF Parser)
职责: 负责将海量页面的数学 PDF 逐页切割为高清图片，为下游视觉大模型提供输入源。
设计亮点: 采用生成器 (Generator) 模式实现 O(1) 的极低内存占用，彻底杜绝 OOM 溢出风险。
=============================================================================
"""
import io
import os
import fitz
import time

def process_math_pdf(pdf_path:str):
    """
    流式解析数学 PDF (Streaming PDF Processor)
    
    设计亮点 1: 幂等性与断点续传 (Idempotency)
    每次处理前，先去目标文件夹检查对应的 Markdown 文件是否已经存在。如果存在，直接 continue。
    这意味着即使脚本在中途崩溃，重新运行也不会造成重复计算，极大地节省了 API 成本和时间。
    
    设计亮点 2: 惰性求值 (Lazy Evaluation via Yield)
    没有把 100 张图片全放在一个 List 里返回（那会瞬间撑爆内存），而是使用 yield。
    读一页，切一图，抛出一个路径，等下游处理完，再读下一页。内存占用永远保持在 1 页的水平。
    
    Args:
        pdf_path: PDF 文件的本地绝对或相对路径。
        
    Yields:
        tuple: (当前页码 page_num, 生成的高清图片路径 image_path)
    """
    if not os.path.exists(pdf_path):
        print(f'错误,未找到文件{pdf_path}')
        return

    zoom_factor=4.0
    mat=fitz.Matrix(zoom_factor,zoom_factor)

    with fitz.open(pdf_path) as doc:
        for page_num in range(len(doc)-5):
            page=doc[page_num+5]

            md_path=f'data/clean_md/textbook_page_{page_num}.md'
            if os.path.exists(md_path):
                print('触发断点续传')
                continue

            try:
                pix = page.get_pixmap(matrix=mat,alpha=False)
                image_path=os.path.join('temp_pdf_images',f'page_{page_num}.png')
                pix.save(image_path)
                yield page_num,image_path

            except Exception as e:
                print(f'第{page_num}页,发生崩溃:{str(e)}')


if __name__ == '__main__':
    current_script_dir=os.path.dirname(os.path.abspath(__file__))
    test_pdf_file='【人教版五四制】七年级下册数学电子课本.pdf'
    final_path=os.path.join(current_script_dir,'7-9_grades',test_pdf_file)
    print(final_path)
    
    for page,img_path in process_math_pdf(final_path):
        if page>=2:
            break